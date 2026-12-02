package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	ScopeRead = "read"
	ScopeFull = "full"
)

type Token struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Scope    string    `json:"scope"`
	Hash     string    `json:"hash"`
	Created  time.Time `json:"created"`
	LastUsed time.Time `json:"last_used,omitzero"`
	// Internet: token boleh dipakai dari internet (Tailscale Funnel).
	// Default false: hanya dari PC ini, jaringan lokal, dan Tailscale.
	Internet bool `json:"internet"`
}

// Store menyimpan token, password admin, dan log aktivitas di DataDir.
// File token dibaca ulang kalau berubah, supaya perintah CLI
// (obs-bridge token create/revoke) langsung berlaku di service yang sedang jalan.
type Store struct {
	dir string

	mu        sync.Mutex
	tokens    []Token
	tokMod    time.Time
	lastSaved map[string]time.Time

	logMu sync.Mutex
}

func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, lastSaved: map[string]time.Time{}}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) tokenPath() string { return filepath.Join(s.dir, "tokens.json") }
func (s *Store) adminPath() string { return filepath.Join(s.dir, "admin.json") }
func (s *Store) logPath() string   { return filepath.Join(s.dir, "activity.jsonl") }

func (s *Store) reloadLocked() error {
	fi, err := os.Stat(s.tokenPath())
	if errors.Is(err, os.ErrNotExist) {
		s.tokens = nil
		s.tokMod = time.Time{}
		return nil
	}
	if err != nil {
		return err
	}
	if fi.ModTime().Equal(s.tokMod) && s.tokens != nil {
		return nil
	}
	b, err := os.ReadFile(s.tokenPath())
	if err != nil {
		return err
	}
	var toks []Token
	if err := json.Unmarshal(b, &toks); err != nil {
		return fmt.Errorf("tokens.json rusak: %w", err)
	}
	if toks == nil {
		toks = []Token{}
	}
	s.tokens = toks
	s.tokMod = fi.ModTime()
	return nil
}

func writeFileAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (s *Store) saveLocked() error {
	b, err := json.MarshalIndent(s.tokens, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(s.tokenPath(), b); err != nil {
		return err
	}
	if fi, err := os.Stat(s.tokenPath()); err == nil {
		s.tokMod = fi.ModTime()
	}
	return nil
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func randString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// CreateToken membuat token baru. Nilai token hanya dikembalikan di sini.
func (s *Store) CreateToken(name, scope string, internet bool) (Token, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Token{}, "", errors.New("nama token wajib diisi")
	}
	if len(name) > 60 {
		return Token{}, "", errors.New("nama token maksimal 60 karakter")
	}
	if scope == "" {
		scope = ScopeFull
	}
	if scope != ScopeRead && scope != ScopeFull {
		return Token{}, "", errors.New(`izin token harus "read" atau "full"`)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return Token{}, "", err
	}
	secret := "obsb_" + randString(32)
	t := Token{ID: randString(6), Name: name, Scope: scope, Hash: hashToken(secret), Created: time.Now().UTC(), Internet: internet}
	s.tokens = append(s.tokens, t)
	if err := s.saveLocked(); err != nil {
		return Token{}, "", err
	}
	return t, secret, nil
}

func (s *Store) ListTokens() ([]Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return nil, err
	}
	out := make([]Token, len(s.tokens))
	copy(out, s.tokens)
	for i := range out {
		out[i].Hash = ""
	}
	return out, nil
}

func (s *Store) RevokeToken(id string) (Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return Token{}, err
	}
	for i, t := range s.tokens {
		if t.ID == id {
			s.tokens = append(s.tokens[:i], s.tokens[i+1:]...)
			return t, s.saveLocked()
		}
	}
	return Token{}, fmt.Errorf("token dengan id %q tidak ada", id)
}

// SetTokenInternet mengubah izin token untuk dipakai dari internet.
func (s *Store) SetTokenInternet(id string, allow bool) (Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return Token{}, err
	}
	for i := range s.tokens {
		if s.tokens[i].ID == id {
			s.tokens[i].Internet = allow
			t := s.tokens[i]
			t.Hash = ""
			return t, s.saveLocked()
		}
	}
	return Token{}, fmt.Errorf("token dengan id %q tidak ada", id)
}

// VerifyToken mengembalikan token yang cocok dan mencatat waktu terakhir dipakai.
func (s *Store) VerifyToken(secret string) (Token, bool) {
	if !strings.HasPrefix(secret, "obsb_") {
		return Token{}, false
	}
	h := hashToken(secret)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(); err != nil {
		return Token{}, false
	}
	for i := range s.tokens {
		if subtle.ConstantTimeCompare([]byte(s.tokens[i].Hash), []byte(h)) == 1 {
			now := time.Now().UTC()
			s.tokens[i].LastUsed = now
			if now.Sub(s.lastSaved[s.tokens[i].ID]) > 30*time.Second {
				s.lastSaved[s.tokens[i].ID] = now
				_ = s.saveLocked()
			}
			return s.tokens[i], true
		}
	}
	return Token{}, false
}

// --- Password admin dashboard ---

// PublicMinPassword adalah panjang minimal password admin untuk menyalakan Funnel.
const PublicMinPassword = 12

type adminFile struct {
	PasswordHash string `json:"password_hash"`
	// Long: password minimal 12 karakter (syarat Funnel). nil untuk file lama
	// yang dibuat sebelum info ini dicatat.
	Long *bool `json:"long,omitempty"`
}

func (s *Store) SetAdminPassword(pw string) error {
	if len(pw) < 8 {
		return errors.New("password admin minimal 8 karakter")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	long := len([]rune(pw)) >= PublicMinPassword
	b, _ := json.Marshal(adminFile{PasswordHash: string(h), Long: &long})
	return writeFileAtomic(s.adminPath(), b)
}

func (s *Store) adminFile() adminFile {
	var a adminFile
	b, err := os.ReadFile(s.adminPath())
	if err != nil {
		return a
	}
	if json.Unmarshal(b, &a) != nil {
		return adminFile{}
	}
	return a
}

func (s *Store) adminHash() string { return s.adminFile().PasswordHash }

// AdminPasswordLong: known=false kalau panjang password belum pernah dicatat.
func (s *Store) AdminPasswordLong() (long, known bool) {
	a := s.adminFile()
	if a.Long == nil {
		return false, false
	}
	return *a.Long, true
}

// RecordAdminPasswordLength mencatat panjang password admin yang sudah
// diverifikasi (untuk file admin.json lama).
func (s *Store) RecordAdminPasswordLength(pw string) error {
	a := s.adminFile()
	if a.PasswordHash == "" || !s.CheckAdminPassword(pw) {
		return errors.New("password admin salah")
	}
	long := len([]rune(pw)) >= PublicMinPassword
	a.Long = &long
	b, _ := json.Marshal(a)
	return writeFileAtomic(s.adminPath(), b)
}

func (s *Store) HasAdminPassword() bool { return s.adminHash() != "" }

func (s *Store) CheckAdminPassword(pw string) bool {
	h := s.adminHash()
	return h != "" && bcrypt.CompareHashAndPassword([]byte(h), []byte(pw)) == nil
}

// --- Log aktivitas ---

type Activity struct {
	Time   time.Time `json:"time"`
	Token  string    `json:"token"`
	Tool   string    `json:"tool"`
	Args   string    `json:"args,omitempty"`
	OK     bool      `json:"ok"`
	Result string    `json:"result,omitempty"`
	// Origin: asal permintaan (lokal, Tailscale, atau internet) beserta IP.
	Origin *Origin `json:"origin,omitempty"`
}

const logRetention = 30 * 24 * time.Hour

func (s *Store) Log(a Activity) {
	if a.Time.IsZero() {
		a.Time = time.Now().UTC()
	}
	b, err := json.Marshal(a)
	if err != nil {
		return
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	f, err := os.OpenFile(s.logPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}

func (s *Store) readLog() []Activity {
	f, err := os.Open(s.logPath())
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Activity
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var a Activity
		if json.Unmarshal(sc.Bytes(), &a) == nil {
			out = append(out, a)
		}
	}
	return out
}

// RecentActivity mengembalikan maksimal limit entri terbaru (terbaru dulu).
func (s *Store) RecentActivity(token string, limit int) []Activity {
	s.logMu.Lock()
	all := s.readLog()
	s.logMu.Unlock()
	var out []Activity
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		if token == "" || all[i].Token == token {
			out = append(out, all[i])
		}
	}
	return out
}

// PruneLog membuang entri yang lebih tua dari 30 hari.
func (s *Store) PruneLog(now time.Time) error {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	all := s.readLog()
	var keep []byte
	dropped := 0
	for _, a := range all {
		if now.Sub(a.Time) > logRetention {
			dropped++
			continue
		}
		b, _ := json.Marshal(a)
		keep = append(append(keep, b...), '\n')
	}
	if dropped == 0 {
		return nil
	}
	return writeFileAtomic(s.logPath(), keep)
}
