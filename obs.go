package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// Status koneksi ke OBS.
const (
	StateConnecting = "menyambung"
	StateConnected  = "tersambung"
	StateWaiting    = "menunggu_obs"
	StateWSDisabled = "websocket_mati"
	StateAuthFailed = "password_salah"
	StateError      = "error"
)

// OBSError adalah kegagalan request yang dilaporkan obs-websocket.
type OBSError struct {
	RequestType string
	Code        int
	Comment     string
}

func (e *OBSError) Error() string {
	return fmt.Sprintf("OBS menolak %s (kode %d): %s", e.RequestType, e.Code, e.Comment)
}

// ErrNotConnected dikembalikan kalau bridge belum tersambung ke OBS.
type ErrNotConnected struct{ Status ConnStatus }

func (e *ErrNotConnected) Error() string {
	return "OBS belum tersambung: " + e.Status.Message
}

type ConnStatus struct {
	State       string    `json:"state"`
	Message     string    `json:"message"`
	Fix         string    `json:"fix,omitempty"`
	URL         string    `json:"url"`
	OBSVersion  string    `json:"obs_version,omitempty"`
	WSVersion   string    `json:"websocket_version,omitempty"`
	ConnectedAt time.Time `json:"connected_at,omitzero"`
}

type obsMsg struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d"`
}

type obsResponse struct {
	RequestType   string `json:"requestType"`
	RequestID     string `json:"requestId"`
	RequestStatus struct {
		Result  bool   `json:"result"`
		Code    int    `json:"code"`
		Comment string `json:"comment"`
	} `json:"requestStatus"`
	ResponseData json.RawMessage `json:"responseData"`
}

// OBS mengelola satu koneksi ke obs-websocket dan menyambung ulang sendiri.
type OBS struct {
	URL      string
	Password func() (string, error)
	// WSEnabled memberi tahu apakah websocket diaktifkan di config OBS (untuk
	// membedakan "OBS belum dibuka" dari "websocket mati"). Boleh nil.
	WSEnabled func() (enabled bool, known bool)
	Retry     time.Duration

	mu      sync.Mutex
	conn    *websocket.Conn
	pending map[string]chan *obsResponse
	status  ConnStatus
	nextID  atomic.Uint64
	changed chan struct{} // ditutup lalu diganti setiap status berubah
}

func (o *OBS) init() {
	if o.pending == nil {
		o.pending = map[string]chan *obsResponse{}
	}
	if o.changed == nil {
		o.changed = make(chan struct{})
	}
}

func (o *OBS) setStatus(s ConnStatus) {
	o.mu.Lock()
	o.init()
	s.URL = o.URL
	o.status = s
	close(o.changed)
	o.changed = make(chan struct{})
	o.mu.Unlock()
}

func (o *OBS) Status() ConnStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.status
	if s.State == "" {
		s = ConnStatus{State: StateConnecting, Message: "Sedang menyambung ke OBS.", URL: o.URL}
	}
	return s
}

// WaitConnected menunggu sampai tersambung atau ctx habis.
func (o *OBS) WaitConnected(ctx context.Context) error {
	for {
		o.mu.Lock()
		o.init()
		ok := o.status.State == StateConnected
		ch := o.changed
		o.mu.Unlock()
		if ok {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Run menyambung dan menyambung ulang sampai ctx dibatalkan.
func (o *OBS) Run(ctx context.Context) {
	retry := o.Retry
	if retry == 0 {
		retry = 3 * time.Second
	}
	for ctx.Err() == nil {
		done, err := o.connect(ctx)
		if err == nil {
			select {
			case <-done:
			case <-ctx.Done():
			}
			o.closeConn("bridge berhenti")
			if ctx.Err() == nil {
				o.setStatus(ConnStatus{State: StateWaiting, Message: "Koneksi ke OBS terputus (OBS ditutup?). Menyambung ulang otomatis.", Fix: "Buka OBS lagi; bridge akan tersambung sendiri."})
			}
		} else {
			o.setStatus(o.describeErr(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

type authError struct{ msg string }

func (e *authError) Error() string { return e.msg }

func (o *OBS) describeErr(err error) ConnStatus {
	var ae *authError
	if errors.As(err, &ae) {
		return ConnStatus{
			State:   StateAuthFailed,
			Message: "OBS menolak password websocket: " + ae.msg,
			Fix:     "Samakan password: di OBS buka Tools → WebSocket Server Settings → Show Connect Info, lalu isi obs_password di config bridge (atau kosongkan supaya dibaca otomatis).",
		}
	}
	if o.WSEnabled != nil {
		if enabled, known := o.WSEnabled(); known && !enabled {
			return ConnStatus{
				State:   StateWSDisabled,
				Message: "WebSocket server OBS belum diaktifkan.",
				Fix:     "Di OBS buka Tools → WebSocket Server Settings, centang Enable WebSocket server, lalu Apply.",
			}
		}
	}
	return ConnStatus{
		State:   StateWaiting,
		Message: "OBS belum terbuka atau websocket belum bisa dihubungi (" + shortErr(err) + ").",
		Fix:     "Buka OBS. Kalau OBS sudah terbuka, pastikan Tools → WebSocket Server Settings → Enable WebSocket server menyala dan port-nya sama dengan config bridge.",
	}
}

func shortErr(err error) string {
	s := err.Error()
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

func obsAuth(password, salt, challenge string) string {
	a := sha256.Sum256([]byte(password + salt))
	secret := base64.StdEncoding.EncodeToString(a[:])
	b := sha256.Sum256([]byte(secret + challenge))
	return base64.StdEncoding.EncodeToString(b[:])
}

func (o *OBS) connect(ctx context.Context) (<-chan struct{}, error) {
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(dctx, o.URL, &websocket.DialOptions{Subprotocols: []string{"obswebsocket.json"}})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(64 << 20) // screenshot bisa besar
	fail := func(err error) (<-chan struct{}, error) {
		conn.Close(websocket.StatusNormalClosure, "")
		return nil, err
	}

	var hello struct {
		Op int `json:"op"`
		D  struct {
			OBSWebSocketVersion string `json:"obsWebSocketVersion"`
			RPCVersion          int    `json:"rpcVersion"`
			Authentication      *struct {
				Challenge string `json:"challenge"`
				Salt      string `json:"salt"`
			} `json:"authentication"`
		} `json:"d"`
	}
	if err := readJSON(dctx, conn, &hello); err != nil {
		return fail(err)
	}
	if hello.Op != 0 {
		return fail(fmt.Errorf("pesan pertama dari OBS bukan Hello (op %d)", hello.Op))
	}
	identify := map[string]any{"rpcVersion": 1, "eventSubscriptions": 0}
	if a := hello.D.Authentication; a != nil {
		pw := ""
		if o.Password != nil {
			pw, err = o.Password()
			if err != nil {
				return fail(&authError{"password tidak bisa dibaca: " + err.Error()})
			}
		}
		if pw == "" {
			return fail(&authError{"OBS meminta password tetapi password tidak ditemukan"})
		}
		identify["authentication"] = obsAuth(pw, a.Salt, a.Challenge)
	}
	if err := writeJSON(dctx, conn, map[string]any{"op": 1, "d": identify}); err != nil {
		return fail(err)
	}
	var identified obsMsg
	if err := readJSON(dctx, conn, &identified); err != nil {
		if websocket.CloseStatus(err) == 4009 {
			return fail(&authError{"password tidak cocok"})
		}
		return fail(err)
	}
	if identified.Op != 2 {
		return fail(fmt.Errorf("OBS tidak mengonfirmasi Identify (op %d)", identified.Op))
	}

	done := make(chan struct{})
	o.mu.Lock()
	o.init()
	o.conn = conn
	o.mu.Unlock()
	go o.readLoop(conn, done)

	st := ConnStatus{State: StateConnected, Message: "Tersambung ke OBS.", WSVersion: hello.D.OBSWebSocketVersion, ConnectedAt: time.Now()}
	vctx, vcancel := context.WithTimeout(ctx, 5*time.Second)
	defer vcancel()
	var v struct {
		OBSVersion string `json:"obsVersion"`
	}
	if err := o.callConn(vctx, conn, "GetVersion", nil, &v); err == nil {
		st.OBSVersion = v.OBSVersion
	}
	o.setStatus(st)
	return done, nil
}

func (o *OBS) readLoop(conn *websocket.Conn, done chan struct{}) {
	defer close(done)
	for {
		var m obsMsg
		if err := readJSON(context.Background(), conn, &m); err != nil {
			o.mu.Lock()
			if o.conn == conn {
				o.conn = nil
			}
			for id, ch := range o.pending {
				close(ch)
				delete(o.pending, id)
			}
			o.mu.Unlock()
			return
		}
		if m.Op != 7 {
			continue // event dan pesan lain tidak dipakai
		}
		var r obsResponse
		if json.Unmarshal(m.D, &r) != nil {
			continue
		}
		o.mu.Lock()
		ch := o.pending[r.RequestID]
		delete(o.pending, r.RequestID)
		o.mu.Unlock()
		if ch != nil {
			ch <- &r
		}
	}
}

func (o *OBS) closeConn(reason string) {
	o.mu.Lock()
	c := o.conn
	o.conn = nil
	o.mu.Unlock()
	if c != nil {
		c.Close(websocket.StatusNormalClosure, reason)
	}
}

// Call mengirim satu request ke OBS. data boleh nil; out boleh nil.
func (o *OBS) Call(ctx context.Context, requestType string, data any, out any) error {
	o.mu.Lock()
	o.init()
	conn := o.conn
	connected := o.status.State == StateConnected
	o.mu.Unlock()
	if conn == nil || !connected {
		return &ErrNotConnected{Status: o.Status()}
	}
	return o.callConn(ctx, conn, requestType, data, out)
}

func (o *OBS) callConn(ctx context.Context, conn *websocket.Conn, requestType string, data any, out any) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
	}
	id := strconv.FormatUint(o.nextID.Add(1), 10)
	ch := make(chan *obsResponse, 1)
	o.mu.Lock()
	o.init()
	o.pending[id] = ch
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.pending, id)
		o.mu.Unlock()
	}()
	d := map[string]any{"requestType": requestType, "requestId": id}
	if data != nil {
		d["requestData"] = data
	}
	if err := writeJSON(ctx, conn, map[string]any{"op": 6, "d": d}); err != nil {
		return &ErrNotConnected{Status: ConnStatus{State: StateError, Message: "koneksi ke OBS terputus (" + shortErr(err) + ")"}}
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return &ErrNotConnected{Status: ConnStatus{State: StateWaiting, Message: "koneksi ke OBS terputus saat menunggu jawaban"}}
		}
		if !r.RequestStatus.Result {
			return &OBSError{RequestType: requestType, Code: r.RequestStatus.Code, Comment: r.RequestStatus.Comment}
		}
		if out != nil && len(r.ResponseData) > 0 {
			return json.Unmarshal(r.ResponseData, out)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("OBS tidak menjawab %s: %w", requestType, ctx.Err())
	}
}

func readJSON(ctx context.Context, c *websocket.Conn, v any) error {
	_, b, err := c.Read(ctx)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(ctx context.Context, c *websocket.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Write(ctx, websocket.MessageText, b)
}
