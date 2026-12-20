// Package e2e 实现客户端与服务端之间的端到端加密（仅传输层加解密与密钥管理）。
// 协议与 Python 版 shelldeck/e2e.py 完全互通。
package e2e

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/hkdf"
)

// KeyFile 保存服务端长期静态 X25519 私钥的文件名（内容为 base64 编码的 32 字节 raw 私钥）。
const KeyFile = "e2e-key"

const info = "shelldeck e2e v1"

// ServerKey 读取 cfgDir/e2e-key；不存在或损坏时生成并保存（权限 0600）。
func ServerKey(cfgDir string) (*ecdh.PrivateKey, error) {
	path := filepath.Join(cfgDir, KeyFile)
	if raw, err := os.ReadFile(path); err == nil {
		if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw))); err == nil && len(b) == 32 {
			if key, err := ecdh.X25519().NewPrivateKey(b); err == nil {
				return key, nil
			}
		}
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return nil, err
	}
	if err := writePrivate(path, base64.StdEncoding.EncodeToString(key.Bytes())); err != nil {
		return nil, err
	}
	return key, nil
}

func writePrivate(path, text string) error {
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return err
	}
	// ponytail: Windows 上 chmod 基本无效，用户配置目录本身已私有
	_ = os.Chmod(path, 0o600)
	return nil
}

// Public 返回服务端静态公钥，base64url 无填充（用于 #k= 与 /e2e/key）。
func Public(cfgDir string) (string, error) {
	key, err := ServerKey(cfgDir)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), nil
}

// Session 为一个通道的密钥（服务端侧）。
type Session struct {
	Reply []byte

	in, out   cipher.AEAD
	nIn, nOut uint64
}

// NewSession 处理客户端 32 字节临时公钥并生成服务端临时密钥与回复。
func NewSession(static *ecdh.PrivateKey, clientEph []byte) (*Session, error) {
	if len(clientEph) != 32 {
		return nil, errors.New("e2e: client ephemeral key must be 32 bytes")
	}
	if static == nil {
		return nil, errors.New("e2e: nil static key")
	}
	peer, err := ecdh.X25519().NewPublicKey(clientEph)
	if err != nil {
		return nil, err
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	reply := eph.PublicKey().Bytes()
	shared1, err := static.ECDH(peer)
	if err != nil {
		return nil, err
	}
	shared2, err := eph.ECDH(peer)
	if err != nil {
		return nil, err
	}
	okm, err := derive(append(shared1, shared2...), append(append([]byte{}, clientEph...), reply...))
	if err != nil {
		return nil, err
	}
	in, err := newGCM(okm[:32])
	if err != nil {
		return nil, err
	}
	out, err := newGCM(okm[32:])
	if err != nil {
		return nil, err
	}
	return &Session{Reply: reply, in: in, out: out}, nil
}

func derive(ikm, salt []byte) ([]byte, error) {
	okm := make([]byte, 64)
	if _, err := io.ReadFull(hkdf.New(sha256.New, ikm, salt, []byte(info)), okm); err != nil {
		return nil, err
	}
	return okm, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func nonce(n uint64) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint64(b[4:], n)
	return b
}

func open(aead cipher.AEAD, n *uint64, frame []byte) ([]byte, error) {
	data, err := aead.Open(nil, nonce(*n), frame, nil)
	if err != nil {
		return nil, err
	}
	*n++
	return data, nil
}

func seal(aead cipher.AEAD, n *uint64, data []byte) []byte {
	frame := aead.Seal(nil, nonce(*n), data, nil)
	*n++
	return frame
}

// Open 解密客户端发来的帧；失败时计数器不递增。
func (s *Session) Open(frame []byte) ([]byte, error) {
	return open(s.in, &s.nIn, frame)
}

// Seal 加密发往客户端的帧。
func (s *Session) Seal(data []byte) ([]byte, error) {
	return seal(s.out, &s.nOut, data), nil
}

// Client 为客户端侧（用于测试，App 用 CryptoKit 实现同样的协议）。
type Client struct {
	Hello []byte

	static    *ecdh.PublicKey
	eph       *ecdh.PrivateKey
	in, out   cipher.AEAD
	nIn, nOut uint64
}

// NewClient 生成客户端临时密钥；Hello 为 32 字节临时公钥。
func NewClient(serverPub []byte) (*Client, error) {
	if len(serverPub) != 32 {
		return nil, errors.New("e2e: server public key must be 32 bytes")
	}
	static, err := ecdh.X25519().NewPublicKey(serverPub)
	if err != nil {
		return nil, err
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Client{Hello: eph.PublicKey().Bytes(), static: static, eph: eph}, nil
}

// Finish 用服务端回复的 32 字节临时公钥派生会话密钥。
func (c *Client) Finish(reply []byte) error {
	if len(reply) != 32 {
		return errors.New("e2e: server reply must be 32 bytes")
	}
	peer, err := ecdh.X25519().NewPublicKey(reply)
	if err != nil {
		return err
	}
	shared1, err := c.eph.ECDH(c.static)
	if err != nil {
		return err
	}
	shared2, err := c.eph.ECDH(peer)
	if err != nil {
		return err
	}
	salt := append(append([]byte{}, c.Hello...), reply...)
	okm, err := derive(append(shared1, shared2...), salt)
	if err != nil {
		return err
	}
	out, err := newGCM(okm[:32])
	if err != nil {
		return err
	}
	in, err := newGCM(okm[32:])
	if err != nil {
		return err
	}
	c.out, c.in = out, in
	c.nIn, c.nOut = 0, 0
	return nil
}

// Seal 加密发往服务端的帧。
func (c *Client) Seal(data []byte) ([]byte, error) {
	if c.out == nil {
		return nil, errors.New("e2e: handshake not finished")
	}
	return seal(c.out, &c.nOut, data), nil
}

// Open 解密服务端发来的帧；失败时计数器不递增。
func (c *Client) Open(frame []byte) ([]byte, error) {
	if c.in == nil {
		return nil, errors.New("e2e: handshake not finished")
	}
	return open(c.in, &c.nIn, frame)
}
