package main

import (
	"context"
	"encoding/base64"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
)

// fakeOBS meniru sebagian obs-websocket 5 dengan state di memori.
type fakeOBS struct {
	t        *testing.T
	password string

	mu         sync.Mutex
	scenes     []string // urutan panel Scenes, atas ke bawah
	program    string
	preview    string
	studio     bool
	streaming  bool
	recording  bool
	inputs     map[string]*fInput
	items      map[string][]*fItem // index 0 = paling bawah
	nextItem   int
	transNames []string
	transCur   string
	transDur   int
	filters    map[string][]map[string]any
	calls      []string
	conns      []*websocket.Conn
	srv        *httptest.Server
}

type fInput struct {
	kind     string
	settings map[string]any
	audio    bool
	muted    bool
	volMul   float64
}

type fItem struct {
	id      int
	source  string
	enabled bool
	locked  bool
	tr      map[string]any
}

func newFakeOBS(t *testing.T, password string) *fakeOBS {
	f := &fakeOBS{
		t: t, password: password,
		scenes:     []string{"Starting Soon", "Live", "BRB", "Ending"},
		program:    "Live",
		preview:    "Starting Soon",
		inputs:     map[string]*fInput{},
		items:      map[string][]*fItem{},
		transNames: []string{"Fade", "Cut"},
		transCur:   "Fade",
		transDur:   300,
		filters:    map[string][]map[string]any{},
	}
	f.inputs["Mic/Aux"] = &fInput{kind: "pulse_input_capture", settings: map[string]any{}, audio: true, volMul: 1}
	f.inputs["Saweria Mediashare"] = &fInput{kind: "browser_source", settings: map[string]any{"url": "https://saweria.co/widgets/old", "width": 1920, "height": 1080}, audio: true, volMul: 1}
	f.inputs["Kamera"] = &fInput{kind: "v4l2_input", settings: map[string]any{}}
	f.addItem("Live", "Kamera", 1280, 720)
	f.addItem("Live", "Saweria Mediashare", 1920, 1080)
	f.addItem("Starting Soon", "Saweria Mediashare", 1920, 1080)
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOBS) URL() string { return "ws" + strings.TrimPrefix(f.srv.URL, "http") }

func (f *fakeOBS) addItem(scene, source string, w, h float64) *fItem {
	f.nextItem++
	it := &fItem{id: f.nextItem, source: source, enabled: true, tr: map[string]any{
		"positionX": 0.0, "positionY": 0.0, "scaleX": 1.0, "scaleY": 1.0, "rotation": 0.0, "alignment": 5.0,
		"sourceWidth": w, "sourceHeight": h, "boundsType": boundsNone, "boundsWidth": 0.0, "boundsHeight": 0.0,
	}}
	recalc(it.tr)
	f.items[scene] = append(f.items[scene], it)
	return it
}

func recalc(t map[string]any) {
	if t["boundsType"] != boundsNone {
		t["width"], t["height"] = num(t, "boundsWidth"), num(t, "boundsHeight")
	} else {
		t["width"], t["height"] = num(t, "sourceWidth")*num(t, "scaleX"), num(t, "sourceHeight")*num(t, "scaleY")
	}
}

// dropConnections memutus semua klien (meniru OBS ditutup).
func (f *fakeOBS) dropConnections() {
	f.mu.Lock()
	cs := f.conns
	f.conns = nil
	f.mu.Unlock()
	for _, c := range cs {
		c.Close(websocket.StatusGoingAway, "bye")
	}
}

func (f *fakeOBS) called(req string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == req {
			n++
		}
	}
	return n
}

func (f *fakeOBS) serve(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"obswebsocket.json"}})
	if err != nil {
		return
	}
	f.mu.Lock()
	f.conns = append(f.conns, c)
	f.mu.Unlock()
	ctx := context.Background()
	hello := map[string]any{"obsWebSocketVersion": "5.7.4", "rpcVersion": 1}
	if f.password != "" {
		hello["authentication"] = map[string]any{"challenge": "chal", "salt": "salt"}
	}
	writeJSON(ctx, c, map[string]any{"op": 0, "d": hello})
	var id struct {
		Op int `json:"op"`
		D  struct {
			Auth string `json:"authentication"`
		} `json:"d"`
	}
	if readJSON(ctx, c, &id) != nil || id.Op != 1 {
		c.Close(4000, "bad identify")
		return
	}
	if f.password != "" && id.D.Auth != obsAuth(f.password, "salt", "chal") {
		c.Close(4009, "Authentication failed.")
		return
	}
	writeJSON(ctx, c, map[string]any{"op": 2, "d": map[string]any{"negotiatedRpcVersion": 1}})
	for {
		var m struct {
			Op int `json:"op"`
			D  struct {
				Type string         `json:"requestType"`
				ID   string         `json:"requestId"`
				Data map[string]any `json:"requestData"`
			} `json:"d"`
		}
		if err := readJSON(ctx, c, &m); err != nil {
			return
		}
		if m.Op != 6 {
			continue
		}
		f.mu.Lock()
		f.calls = append(f.calls, m.D.Type)
		data, code, comment := f.handle(m.D.Type, m.D.Data)
		f.mu.Unlock()
		resp := map[string]any{"requestType": m.D.Type, "requestId": m.D.ID,
			"requestStatus": map[string]any{"result": code == 100, "code": code, "comment": comment}}
		if data != nil {
			resp["responseData"] = data
		}
		if writeJSON(ctx, c, map[string]any{"op": 7, "d": resp}) != nil {
			return
		}
	}
}

func str(d map[string]any, k string) string { s, _ := d[k].(string); return s }

func (f *fakeOBS) findItem(scene string, id int) *fItem {
	for _, it := range f.items[scene] {
		if it.id == id {
			return it
		}
	}
	return nil
}

func (f *fakeOBS) handle(typ string, d map[string]any) (any, int, string) {
	ok := func(v any) (any, int, string) { return v, 100, "" }
	nf := func(what string) (any, int, string) {
		return nil, 600, "No source was found by the name of `" + what + "`."
	}
	hasScene := func(s string) bool { return slices.Contains(f.scenes, s) }
	sceneArg := func() (string, bool) { s := str(d, "sceneName"); return s, hasScene(s) }

	switch typ {
	case "GetVersion":
		return ok(map[string]any{"obsVersion": "32.2.0", "obsWebSocketVersion": "5.7.4"})
	case "GetSceneCollectionList":
		return ok(map[string]any{"currentSceneCollectionName": "Live Stream"})
	case "GetProfileList":
		return ok(map[string]any{"currentProfileName": "Untitled"})
	case "GetSceneList":
		var sc []map[string]any
		for i, s := range f.scenes {
			sc = append(sc, map[string]any{"sceneName": s, "sceneIndex": len(f.scenes) - 1 - i})
		}
		r := map[string]any{"currentProgramSceneName": f.program, "scenes": sc}
		if f.studio {
			r["currentPreviewSceneName"] = f.preview
		} else {
			r["currentPreviewSceneName"] = nil
		}
		return ok(r)
	case "GetStudioModeEnabled":
		return ok(map[string]any{"studioModeEnabled": f.studio})
	case "GetStreamStatus":
		return ok(map[string]any{"outputActive": f.streaming, "outputDuration": 65000})
	case "GetRecordStatus":
		return ok(map[string]any{"outputActive": f.recording, "outputDuration": 0})
	case "GetStats":
		return ok(map[string]any{"activeFps": 30.0, "cpuUsage": 0.7, "renderSkippedFrames": 1, "outputSkippedFrames": 0, "renderTotalFrames": 9000})
	case "GetVideoSettings":
		return ok(map[string]any{"baseWidth": 1920, "baseHeight": 1080})
	case "CreateScene":
		s := str(d, "sceneName")
		if hasScene(s) || f.inputs[s] != nil {
			return nil, 601, "exists"
		}
		f.scenes = append([]string{s}, f.scenes...)
		return ok(map[string]any{"sceneUuid": "x"})
	case "RemoveScene":
		s, okk := sceneArg()
		if !okk {
			return nf(s)
		}
		f.scenes = slices.DeleteFunc(f.scenes, func(x string) bool { return x == s })
		delete(f.items, s)
		return ok(nil)
	case "SetSceneName":
		s, okk := sceneArg()
		if !okk {
			return nf(s)
		}
		nn := str(d, "newSceneName")
		f.scenes[slices.Index(f.scenes, s)] = nn
		f.items[nn] = f.items[s]
		delete(f.items, s)
		if f.program == s {
			f.program = nn
		}
		return ok(nil)
	case "SetCurrentProgramScene":
		s, okk := sceneArg()
		if !okk {
			return nf(s)
		}
		f.program = s
		return ok(nil)
	case "SetCurrentPreviewScene":
		if !f.studio {
			return nil, 506, "Studio mode is not active."
		}
		s, okk := sceneArg()
		if !okk {
			return nf(s)
		}
		f.preview = s
		return ok(nil)
	case "TriggerStudioModeTransition":
		f.program, f.preview = f.preview, f.program
		return ok(nil)
	case "GetSceneItemList":
		s, okk := sceneArg()
		if !okk {
			return nf(s)
		}
		var out []map[string]any
		for i, it := range f.items[s] {
			in := f.inputs[it.source]
			kind := any(nil)
			stype := "OBS_SOURCE_TYPE_SCENE"
			if in != nil {
				kind, stype = in.kind, "OBS_SOURCE_TYPE_INPUT"
			}
			out = append(out, map[string]any{"sourceName": it.source, "sceneItemId": it.id, "inputKind": kind, "sourceType": stype,
				"sceneItemEnabled": it.enabled, "sceneItemLocked": it.locked, "sceneItemIndex": i, "isGroup": nil, "sceneItemTransform": maps.Clone(it.tr)})
		}
		if out == nil {
			out = []map[string]any{}
		}
		return ok(map[string]any{"sceneItems": out})
	case "GetInputList":
		var out []map[string]any
		for _, n := range slices.Sorted(maps.Keys(f.inputs)) {
			out = append(out, map[string]any{"inputName": n, "inputKind": f.inputs[n].kind})
		}
		return ok(map[string]any{"inputs": out})
	case "CreateInput":
		s, okk := sceneArg()
		if !okk {
			return nf(s)
		}
		n := str(d, "inputName")
		if f.inputs[n] != nil || hasScene(n) {
			return nil, 601, "A source already exists by that input name."
		}
		kind := str(d, "inputKind")
		if !slices.Contains([]string{"image_source", "ffmpeg_source", "browser_source", "text_ft2_source_v2", "color_source_v3"}, kind) {
			return nil, 605, "Your specified input kind is not supported by OBS."
		}
		st, _ := d["inputSettings"].(map[string]any)
		if st == nil {
			st = map[string]any{}
		}
		f.inputs[n] = &fInput{kind: kind, settings: st, audio: kind == "ffmpeg_source" || kind == "browser_source", volMul: 1}
		it := f.addItem(s, n, 800, 600)
		if e, has := d["sceneItemEnabled"].(bool); has {
			it.enabled = e
		}
		return ok(map[string]any{"sceneItemId": it.id})
	case "CreateSceneItem":
		s, okk := sceneArg()
		if !okk {
			return nf(s)
		}
		src := str(d, "sourceName")
		if f.inputs[src] == nil && !hasScene(src) {
			return nf(src)
		}
		it := f.addItem(s, src, 800, 600)
		if e, has := d["sceneItemEnabled"].(bool); has {
			it.enabled = e
		}
		return ok(map[string]any{"sceneItemId": it.id})
	case "GetInputSettings":
		in := f.inputs[str(d, "inputName")]
		if in == nil {
			return nf(str(d, "inputName"))
		}
		return ok(map[string]any{"inputKind": in.kind, "inputSettings": maps.Clone(in.settings)})
	case "SetInputSettings":
		in := f.inputs[str(d, "inputName")]
		if in == nil {
			return nf(str(d, "inputName"))
		}
		st, _ := d["inputSettings"].(map[string]any)
		if ov, has := d["overlay"].(bool); has && !ov {
			in.settings = map[string]any{}
		}
		maps.Copy(in.settings, st)
		return ok(nil)
	case "PressInputPropertiesButton":
		return ok(nil)
	case "RemoveInput":
		n := str(d, "inputName")
		if hasScene(n) {
			return nil, 602, "not an input"
		}
		if f.inputs[n] == nil {
			return nf(n)
		}
		delete(f.inputs, n)
		for s := range f.items {
			f.items[s] = slices.DeleteFunc(f.items[s], func(it *fItem) bool { return it.source == n })
		}
		return ok(nil)
	case "GetSceneItemTransform", "SetSceneItemTransform", "SetSceneItemEnabled", "SetSceneItemLocked", "SetSceneItemIndex", "RemoveSceneItem":
		s, okk := sceneArg()
		if !okk {
			return nf(s)
		}
		it := f.findItem(s, int(num(d, "sceneItemId")))
		if it == nil {
			return nf("item")
		}
		switch typ {
		case "GetSceneItemTransform":
			return ok(map[string]any{"sceneItemTransform": maps.Clone(it.tr)})
		case "SetSceneItemTransform":
			tr, _ := d["sceneItemTransform"].(map[string]any)
			if bt, _ := tr["boundsType"].(string); bt != "" && bt != boundsNone && (num(tr, "boundsWidth") < 1 || num(tr, "boundsHeight") < 1) {
				if _, has := tr["boundsWidth"]; has {
					return nil, 402, "boundsWidth must be >= 1"
				}
			}
			maps.Copy(it.tr, tr)
			recalc(it.tr)
		case "SetSceneItemEnabled":
			it.enabled = d["sceneItemEnabled"].(bool)
		case "SetSceneItemLocked":
			it.locked = d["sceneItemLocked"].(bool)
		case "SetSceneItemIndex":
			idx := int(num(d, "sceneItemIndex"))
			l := slices.DeleteFunc(f.items[s], func(x *fItem) bool { return x == it })
			f.items[s] = slices.Insert(l, min(idx, len(l)), it)
		case "RemoveSceneItem":
			f.items[s] = slices.DeleteFunc(f.items[s], func(x *fItem) bool { return x == it })
		}
		return ok(nil)
	case "GetSourceScreenshot":
		src := str(d, "sourceName")
		if f.inputs[src] == nil && !hasScene(src) {
			return nf(src)
		}
		return ok(map[string]any{"imageData": "data:image/jpg;base64," + base64.StdEncoding.EncodeToString([]byte("JPEG:"+src))})
	case "GetInputVolume", "SetInputVolume", "GetInputMute", "SetInputMute", "ToggleInputMute":
		in := f.inputs[str(d, "inputName")]
		if in == nil {
			return nf(str(d, "inputName"))
		}
		if !in.audio {
			return nil, 604, "The specified input does not support audio."
		}
		switch typ {
		case "GetInputVolume":
			return ok(map[string]any{"inputVolumeMul": in.volMul, "inputVolumeDb": 20 * log10(in.volMul)})
		case "SetInputVolume":
			if v, has := d["inputVolumeMul"]; has {
				in.volMul = v.(float64)
			} else {
				in.volMul = pow10(num(d, "inputVolumeDb") / 20)
			}
		case "GetInputMute":
			return ok(map[string]any{"inputMuted": in.muted})
		case "SetInputMute":
			in.muted = d["inputMuted"].(bool)
		case "ToggleInputMute":
			in.muted = !in.muted
			return ok(map[string]any{"inputMuted": in.muted})
		}
		return ok(nil)
	case "GetSceneTransitionList":
		var tl []map[string]any
		for _, n := range f.transNames {
			tl = append(tl, map[string]any{"transitionName": n, "transitionKind": strings.ToLower(n) + "_transition", "transitionFixed": n == "Cut"})
		}
		return ok(map[string]any{"currentSceneTransitionName": f.transCur, "transitions": tl})
	case "GetCurrentSceneTransition":
		return ok(map[string]any{"transitionName": f.transCur, "transitionDuration": f.transDur})
	case "SetCurrentSceneTransition":
		f.transCur = str(d, "transitionName")
		return ok(nil)
	case "SetCurrentSceneTransitionDuration":
		f.transDur = int(num(d, "transitionDuration"))
		return ok(nil)
	case "GetSourceFilterList":
		src := str(d, "sourceName")
		if f.inputs[src] == nil && !hasScene(src) {
			return nf(src)
		}
		l := f.filters[src]
		if l == nil {
			l = []map[string]any{}
		}
		return ok(map[string]any{"filters": l})
	case "CreateSourceFilter":
		src := str(d, "sourceName")
		if f.inputs[src] == nil && !hasScene(src) {
			return nf(src)
		}
		if !strings.HasSuffix(str(d, "filterKind"), "_filter") && !strings.Contains(str(d, "filterKind"), "_filter_") {
			return nil, 607, "Your specified filter kind is not supported by OBS."
		}
		f.filters[src] = append(f.filters[src], map[string]any{"filterName": str(d, "filterName"), "filterKind": str(d, "filterKind"), "filterEnabled": true, "filterIndex": len(f.filters[src]), "filterSettings": map[string]any{}})
		return ok(nil)
	case "GetHotkeyList":
		return ok(map[string]any{"hotkeys": []string{"OBSBasic.StartStreaming"}})
	case "StopStream":
		f.streaming = false
		return ok(nil)
	}
	return nil, 204, "Your request type is not valid."
}

func log10(x float64) float64 {
	if x <= 0 {
		return -100
	}
	return math.Log10(x)
}

func pow10(x float64) float64 { return math.Pow(10, x) }

func parseIP(s string) net.IP { return net.ParseIP(s) }
