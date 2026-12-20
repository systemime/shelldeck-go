// Package auth 实现密码、会话、setup code、CLI token 与登录限流。
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/pbkdf2"

	"shelldeck/internal/model"
	"shelldeck/internal/store"
)

const (
	LockTimeoutSeconds = 30 * 60
	MinPassword        = 8
	ShareMinPassword   = 12
	Cookie             = "sd_session"
	TokenHeader        = "x-shelldeck-token"

	passwordKey   = "auth_password_hash"
	strongKey     = "auth_password_strong"
	iterations    = 600000
	touchEvery    = 60
	cacheTTL      = 5
	maxFailDelay  = 300
	freeAttempts  = 5
	passwordBytes = 32
)

type cacheEntry struct {
	at  float64
	row *model.AuthSession
}

type failEntry struct {
	count int
	until float64
	at    float64
}

// Manager 持有配置目录、存储与内存缓存。
type Manager struct {
	cfgDir   string
	st       *store.Store
	mu       sync.Mutex
	cache    map[string]cacheEntry
	failures map[string]failEntry
}

// New 创建认证管理器并确保配置目录存在。
func New(cfgDir string, st *store.Store) *Manager {
	_ = os.MkdirAll(cfgDir, 0o700)
	return &Manager{
		cfgDir:   cfgDir,
		st:       st,
		cache:    map[string]cacheEntry{},
		failures: map[string]failEntry{},
	}
}

func nowSec() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func (m *Manager) file(name string) string { return filepath.Join(m.cfgDir, name) }

func (m *Manager) writePrivate(name, text string) error {
	p := m.file(name)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		return err
	}
	_ = os.Chmod(p, 0o600)
	return nil
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	digest := pbkdf2.Key([]byte(password), salt, iterations, passwordBytes, sha256.New)
	return fmt.Sprintf("%s:%d:%s", hex.EncodeToString(salt), iterations, hex.EncodeToString(digest)), nil
}

func verifyPassword(password, stored string) bool {
	parts := strings.Split(stored, ":")
	if len(parts) != 3 {
		return false
	}
	salt, err := hex.DecodeString(parts[0])
	if err != nil {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter <= 0 {
		return false
	}
	digest := pbkdf2.Key([]byte(password), salt, iter, passwordBytes, sha256.New)
	return hmac.Equal([]byte(hex.EncodeToString(digest)), []byte(parts[2]))
}

func randToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (m *Manager) stored() string {
	data, err := os.ReadFile(m.file("password"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// HasPassword 报告是否已设置密码。
func (m *Manager) HasPassword() bool { return m.stored() != "" }

// SetPassword 设置密码并写入 password 文件与 settings 镜像。
func (m *Manager) SetPassword(pw string) error {
	hashed, err := hashPassword(pw)
	if err != nil {
		return err
	}
	if err := m.writePrivate("password", hashed); err != nil {
		return err
	}
	if err := m.st.SetSetting(passwordKey, hashed); err != nil {
		return err
	}
	m.noteStrength(pw)
	_ = os.Remove(m.file("setup-code"))
	return nil
}

func (m *Manager) noteStrength(password string) {
	strong := ""
	if utf8.RuneCountInString(password) >= ShareMinPassword {
		strong = "1"
	}
	if m.st.GetSetting(strongKey, "") != strong {
		_ = m.st.SetSetting(strongKey, strong)
	}
}

// CheckPassword 校验密码；成功时刷新密码强度标记。
func (m *Manager) CheckPassword(pw string) bool {
	stored := m.stored()
	ok := stored != "" && verifyPassword(pw, stored)
	if ok {
		m.noteStrength(pw)
	}
	return ok
}

// StrongPassword 报告当前密码是否足够长以启用分享。
func (m *Manager) StrongPassword() bool {
	return m.st.GetSetting(strongKey, "") == "1"
}

// ValidateNew 校验新密码与确认输入；返回错误码，合法时返回 ""。
func (m *Manager) ValidateNew(pw, confirm string) string {
	if utf8.RuneCountInString(pw) < MinPassword {
		return "password_too_short"
	}
	if pw != confirm {
		return "passwords_do_not_match"
	}
	return ""
}

// InitAuth 启动时迁移旧库密码、删除 nopassword、轮换 CLI token，并返回 setup code。
func (m *Manager) InitAuth() string {
	if legacy := m.st.GetSetting(passwordKey, ""); legacy != "" && legacy != m.stored() {
		_ = m.writePrivate("password", legacy)
	}
	if stored := m.stored(); stored != "" && verifyPassword("nopassword", stored) {
		_ = os.Remove(m.file("password"))
		_ = m.st.DeleteSetting(passwordKey)
	}
	m.CLIToken()
	return m.SetupCode()
}

// SetupCode 在无密码时生成并保存一次性 setup code（xx-xx-xx）。
func (m *Manager) SetupCode() string {
	if m.HasPassword() {
		return ""
	}
	p := m.file("setup-code")
	if data, err := os.ReadFile(p); err == nil {
		return strings.TrimSpace(string(data))
	}
	parts := make([]string, 3)
	for i := range parts {
		b := make([]byte, 2)
		_, _ = rand.Read(b)
		parts[i] = hex.EncodeToString(b)
	}
	code := strings.Join(parts, "-")
	_ = m.writePrivate("setup-code", code)
	return code
}

// CLIToken 生成并保存新的 CLI token。
func (m *Manager) CLIToken() string {
	token := randToken(32)
	_ = m.writePrivate("cli-token", token)
	return token
}

// ReadCLIToken 读取当前 CLI token。
func (m *Manager) ReadCLIToken() string {
	data, err := os.ReadFile(m.file("cli-token"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// CLIOk 常量时间比较 CLI token。
func (m *Manager) CLIOk(token string) bool {
	expected := m.ReadCLIToken()
	return token != "" && expected != "" &&
		subtle.ConstantTimeCompare([]byte(token), []byte(expected)) == 1
}

// ---------------------------------------------------------------- 会话

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewSession 创建登录会话并返回原始 token（库存 sha256）。
func (m *Manager) NewSession(client, via, kind string) string {
	token := randToken(32)
	_ = m.st.AddAuthSession(hashToken(token), nowSec(), client, via, kind)
	return token
}

func copySession(r *model.AuthSession) *model.AuthSession {
	if r == nil {
		return nil
	}
	cp := *r
	return &cp
}

func (m *Manager) row(h string) *model.AuthSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := nowSec()
	if hit, ok := m.cache[h]; ok && now-hit.at < cacheTTL {
		return copySession(hit.row)
	}
	r, _ := m.st.GetAuthSession(h)
	if r != nil {
		m.cache[h] = cacheEntry{at: now, row: copySession(r)}
	}
	return copySession(r)
}

// Remote 报告该会话是否为远程（iOS app）登录。
func (m *Manager) Remote(h string) bool {
	r := m.row(h)
	return r != nil && r.Kind != nil && *r.Kind == "remote"
}

// Alive 报告会话是否存在且未空闲超时。
func (m *Manager) Alive(h string) bool {
	if h == "" {
		return false
	}
	r := m.row(h)
	return r != nil && nowSec()-r.LastSeen <= LockTimeoutSeconds
}

// SessionHash 返回存活会话 token 的 sha256；空闲超时会话在此删除。
// 缓存与数据库的读写都在 m.mu 保护下，避免与 Touch/EndSession 竞争或把已撤销会话写回缓存。
func (m *Manager) SessionHash(token string) string {
	if token == "" {
		return ""
	}
	h := hashToken(token)
	now := nowSec()
	m.mu.Lock()
	var row *model.AuthSession
	if hit, ok := m.cache[h]; ok && now-hit.at < cacheTTL {
		row = copySession(hit.row)
	} else {
		r, _ := m.st.GetAuthSession(h)
		if r != nil {
			m.cache[h] = cacheEntry{at: now, row: copySession(r)}
		} else {
			delete(m.cache, h)
		}
		row = r
	}
	expired := row != nil && now-row.LastSeen > LockTimeoutSeconds
	if expired {
		_ = m.st.DeleteAuthSessions(h, "")
		delete(m.cache, h)
	}
	m.mu.Unlock()
	if row == nil || expired {
		return ""
	}
	return h
}

// Touch 记录会话活跃（last_seen 写入节流）。
func (m *Manager) Touch(h string) {
	now := nowSec()
	m.mu.Lock()
	hit, ok := m.cache[h]
	if !ok || hit.row == nil || now-hit.row.LastSeen <= touchEvery {
		m.mu.Unlock()
		return
	}
	cp := *hit.row
	cp.LastSeen = now
	hit.row = &cp
	m.cache[h] = hit
	m.mu.Unlock()
	_ = m.st.TouchAuthSession(h, now)
}

// EndSession 结束一个会话。
func (m *Manager) EndSession(h string) {
	m.mu.Lock()
	_ = m.st.DeleteAuthSessions(h, "")
	delete(m.cache, h)
	m.mu.Unlock()
}

// EndOtherSessions 保留 keep 以外的会话全部结束。
func (m *Manager) EndOtherSessions(keep string) {
	m.mu.Lock()
	_ = m.st.DeleteAuthSessions("", keep)
	m.cache = map[string]cacheEntry{}
	m.mu.Unlock()
}

// Reset 清除密码与所有登录，返回新的 setup code。
func (m *Manager) Reset() string {
	_ = os.Remove(m.file("password"))
	_ = m.st.DeleteSetting(passwordKey)
	_ = m.st.DeleteSetting(strongKey)
	_ = os.Remove(m.file("setup-code"))
	m.mu.Lock()
	_ = m.st.DeleteAuthSessions("", "")
	m.cache = map[string]cacheEntry{}
	m.mu.Unlock()
	return m.SetupCode()
}

// BlockedFor 返回客户端需要等待的秒数。
func (m *Manager) BlockedFor(client string) int {
	if len(client) > 200 {
		client = client[:200]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.failures[client]
	if !ok {
		return 0
	}
	wait := int(f.until - nowSec() + 0.999)
	if wait < 0 {
		return 0
	}
	return wait
}

// pruneFailuresLocked 清理过期或长时间无活动的限流记录，防止映射无限增长。
func (m *Manager) pruneFailuresLocked(now float64) {
	if len(m.failures) <= 512 {
		return
	}
	for k, f := range m.failures {
		if f.until < now && now-f.at > 600 {
			delete(m.failures, k)
		}
	}
}

// RecordAttempt 记录一次密码尝试并计算退避时间（5 次免费，之后 2,4,8… 秒，上限 300）。
func (m *Manager) RecordAttempt(client string, ok bool) {
	if len(client) > 200 {
		client = client[:200]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := nowSec()
	if ok {
		delete(m.failures, client)
		return
	}
	m.pruneFailuresLocked(now)
	prev := m.failures[client]
	// 距离上一次尝试已超过 10 分钟则重新计数
	if prev.at > 0 && now-prev.at > 600 {
		prev = failEntry{}
	}
	count := prev.count + 1
	wait := 0
	if count >= freeAttempts {
		exp := count - 4
		if exp >= 9 {
			wait = maxFailDelay
		} else {
			wait = 1 << exp
			if wait > maxFailDelay {
				wait = maxFailDelay
			}
		}
	}
	m.failures[client] = failEntry{count: count, until: now + float64(wait), at: now}
}
