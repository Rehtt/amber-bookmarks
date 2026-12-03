// Package auth 实现单管理员认证：argon2id 密码哈希、会话、登录限速和 setup token。
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Params 是 argon2id 参数。Memory 的单位是 KiB。
// 参数随哈希一起存成 PHC 字符串，所以以后调整默认值不影响已有密码的验证。
type Params struct {
	Memory  uint32
	Time    uint32
	Threads uint8
}

// DefaultParams 为 m=64MiB、t=2、p=1。
var DefaultParams = Params{Memory: 64 * 1024, Time: 2, Threads: 1}

const (
	saltLen = 16
	keyLen  = 32

	// 解析 PHC 字符串时的上限，避免被篡改的哈希触发超大内存分配。
	maxMemoryKiB = 1 << 20
	maxTime      = 16
	maxThreads   = 64
)

var (
	b64 = base64.RawStdEncoding

	errInvalidHash = errors.New("auth: 密码哈希格式无效")
)

// HashPassword 用默认参数哈希密码，返回 PHC 字符串。
func HashPassword(password string) (string, error) {
	return hashPassword(DefaultParams, password)
}

func hashPassword(p Params, password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("生成盐: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, p.Time, p.Memory, p.Threads, keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.Memory, p.Time, p.Threads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// verifyPassword 用哈希里记录的参数重新计算，并用常量时间比较。
// 哈希格式无效时返回错误，密码不匹配时返回 (false, nil)。
func verifyPassword(encoded, password string) (bool, error) {
	// ["", "argon2id", "v=19", "m=..,t=..,p=..", salt, hash]
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, errInvalidHash
	}
	if parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return false, errInvalidHash
	}
	p, err := parseParams(parts[3])
	if err != nil {
		return false, err
	}
	salt, err := b64.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return false, errInvalidHash
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) < 16 || len(want) > 64 {
		return false, errInvalidHash
	}
	got := argon2.IDKey([]byte(password), salt, p.Time, p.Memory, p.Threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// parseParams 解析 "m=65536,t=2,p=1"，要求顺序固定并检查范围。
func parseParams(s string) (Params, error) {
	fields := strings.Split(s, ",")
	if len(fields) != 3 {
		return Params{}, errInvalidHash
	}
	var vals [3]uint64
	for i, key := range []string{"m", "t", "p"} {
		v, ok := strings.CutPrefix(fields[i], key+"=")
		if !ok {
			return Params{}, errInvalidHash
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return Params{}, errInvalidHash
		}
		vals[i] = n
	}
	m, t, p := vals[0], vals[1], vals[2]
	if t < 1 || t > maxTime || p < 1 || p > maxThreads || m < 8*p || m > maxMemoryKiB {
		return Params{}, errInvalidHash
	}
	return Params{Memory: uint32(m), Time: uint32(t), Threads: uint8(p)}, nil
}
