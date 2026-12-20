package auth

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"shelldeck/internal/store"
)

func newTestManager(t *testing.T) (*Manager, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return New(filepath.Join(dir, "cfg"), st), st
}

func TestPasswordHashAndValidation(t *testing.T) {
	m, st := newTestManager(t)
	if m.HasPassword() || m.SetupCode() == "" {
		t.Fatalf("fresh manager should have no password but a setup code")
	}
	if err := m.SetPassword("secret123"); err != nil {
		t.Fatal(err)
	}
	if !m.HasPassword() || m.SetupCode() != "" {
		t.Fatalf("password set state wrong")
	}
	if !m.CheckPassword("secret123") || m.CheckPassword("wrong-pass") {
		t.Fatalf("password check failed")
	}
	data, err := os.ReadFile(m.file("password"))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(strings.TrimSpace(string(data)), ":")
	if len(parts) != 3 || parts[1] != "600000" {
		t.Fatalf("hash format: %q", data)
	}
	if st.GetSetting(passwordKey, "") != strings.TrimSpace(string(data)) {
		t.Fatalf("settings mirror missing")
	}
	if m.StrongPassword() {
		t.Fatalf("8-char password should not be strong")
	}
	cases := []struct{ pw, confirm, want string }{
		{"short", "short", "password_too_short"},
		{"longenough", "different", "passwords_do_not_match"},
		{"longenough", "longenough", ""},
	}
	for _, c := range cases {
		if got := m.ValidateNew(c.pw, c.confirm); got != c.want {
			t.Fatalf("ValidateNew(%q,%q)=%q want %q", c.pw, c.confirm, got, c.want)
		}
	}
	if err := m.SetPassword("a-very-strong-password"); err != nil {
		t.Fatal(err)
	}
	if !m.StrongPassword() || !m.CheckPassword("a-very-strong-password") {
		t.Fatalf("strong password not recorded")
	}
	code := m.Reset()
	if !regexp.MustCompile(`^[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}$`).MatchString(code) {
		t.Fatalf("setup code format: %q", code)
	}
	if m.HasPassword() || m.StrongPassword() || m.CheckPassword("a-very-strong-password") {
		t.Fatalf("reset did not clear password")
	}
}

func TestInitAuthMigrationAndCLIToken(t *testing.T) {
	m, st := newTestManager(t)
	legacy, err := hashPassword("legacy-pass")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(passwordKey, legacy); err != nil {
		t.Fatal(err)
	}
	if code := m.InitAuth(); code != "" {
		t.Fatalf("password exists, setup code = %q", code)
	}
	if !m.CheckPassword("legacy-pass") {
		t.Fatalf("legacy password not migrated")
	}
	token := m.ReadCLIToken()
	if token == "" || !m.CLIOk(token) || m.CLIOk("wrong") || m.CLIOk("") {
		t.Fatalf("cli token check failed")
	}
	if m.ReadCLIToken() != token {
		t.Fatalf("cli token changed on read")
	}
	nopw, _ := hashPassword("nopassword")
	if err := m.writePrivate("password", nopw); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(passwordKey, nopw); err != nil {
		t.Fatal(err)
	}
	code := m.InitAuth()
	if m.HasPassword() || code == "" {
		t.Fatalf("nopassword should be removed, code=%q", code)
	}
	old := token
	m.InitAuth()
	if m.ReadCLIToken() == old {
		t.Fatalf("cli token was not rotated")
	}
	if len(code) != 14 || strings.Count(code, "-") != 2 {
		t.Fatalf("setup code = %q", code)
	}
}

func TestSessionsAndExpiry(t *testing.T) {
	m, st := newTestManager(t)
	token := m.NewSession("browser-1", "local", "browser")
	h := m.SessionHash(token)
	if h == "" || len(h) != 64 {
		t.Fatalf("session hash = %q", h)
	}
	if !m.Alive(h) || m.Remote(h) {
		t.Fatalf("alive/remote wrong")
	}
	if got, _ := st.GetAuthSession(h); got == nil || got.Client == nil || *got.Client != "browser-1" {
		t.Fatalf("stored auth session: %+v", got)
	}
	m.Touch(h)
	if !m.Alive(h) {
		t.Fatalf("alive after touch")
	}
	remoteTok := m.NewSession("app", "local", "remote")
	rh := m.SessionHash(remoteTok)
	if !m.Remote(rh) || !m.Alive(rh) {
		t.Fatalf("remote session not detected")
	}
	if m.SessionHash("bogus-token") != "" {
		t.Fatalf("bogus token accepted")
	}
	old := hashToken("expired-token")
	if err := st.AddAuthSession(old, nowSec()-LockTimeoutSeconds-5, "old", "local", "browser"); err != nil {
		t.Fatal(err)
	}
	if m.SessionHash("expired-token") != "" {
		t.Fatalf("expired token accepted")
	}
	if got, _ := st.GetAuthSession(old); got != nil {
		t.Fatalf("expired session row not removed")
	}
	m.EndSession(h)
	if m.Alive(h) || m.SessionHash(token) != "" {
		t.Fatalf("ended session still alive")
	}
	m.EndOtherSessions(rh)
	if !m.Alive(rh) || m.SessionHash(remoteTok) == "" {
		t.Fatalf("kept session gone")
	}
	m.EndOtherSessions("")
	if list, _ := st.ListAuthSessions(); len(list) != 0 {
		t.Fatalf("sessions remain: %+v", list)
	}
}

func TestRateLimit(t *testing.T) {
	m, _ := newTestManager(t)
	if m.BlockedFor("c") != 0 {
		t.Fatalf("initially blocked")
	}
	for i := 0; i < freeAttempts-1; i++ {
		m.RecordAttempt("c", false)
		if m.BlockedFor("c") != 0 {
			t.Fatalf("blocked too early at %d", i+1)
		}
	}
	m.RecordAttempt("c", false)
	first := m.BlockedFor("c")
	if first < 1 || first > 2 {
		t.Fatalf("5th failure wait = %d", first)
	}
	time.Sleep(2100 * time.Millisecond)
	if m.BlockedFor("c") != 0 {
		t.Fatalf("still blocked after waiting")
	}
	m.RecordAttempt("c", false)
	if got := m.BlockedFor("c"); got < 3 || got > 4 {
		t.Fatalf("6th failure wait = %d", got)
	}
	for i := 0; i < 20; i++ {
		m.RecordAttempt("c", false)
	}
	if got := m.BlockedFor("c"); got > 300 {
		t.Fatalf("cap exceeded: %d", got)
	}
	m.RecordAttempt("c", true)
	if m.BlockedFor("c") != 0 {
		t.Fatalf("success did not clear failures")
	}
}
