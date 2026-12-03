package auth

import (
	"sync"
	"time"
)

// Limiter 是全局的失败计数器。单用户场景按全局计数即可，不区分来源 IP，
// 也就不必处理反向代理后的真实 IP。
//
// 已知取舍：服务暴露在公网时，任何人持续发错误密码都能让管理员暂时登录不了。
//
// 带慢哈希的接口（登录、改密码）必须用 Reserve，不能先 Allow 再 Fail：
// 哈希要排队，“检查”和“记账”之间隔着一次完整的哈希计算，一次并发突发里
// 所有请求都能先通过检查，限速就形同虚设。Reserve 在同一把锁里检查并占用名额，
// 凭据正确时再 Reset 清零。
type Limiter struct {
	now     func() time.Time
	max     int
	window  time.Duration
	lockout time.Duration

	mu       sync.Mutex
	fails    []entry
	nextID   uint64
	lockedTo time.Time // 零值表示未锁定
}

type entry struct {
	id uint64
	at time.Time
}

// NewLimiter 创建限速器：window 内失败 max 次后，拒绝 lockout 这么久。
func NewLimiter(now func() time.Time, max int, window, lockout time.Duration) *Limiter {
	return &Limiter{now: now, max: max, window: window, lockout: lockout}
}

// Allow 报告当前是否允许尝试，不记账。被锁定时返回还需等待的时间。
func (l *Limiter) Allow() (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.checkLocked(l.now())
}

// Fail 记录一次失败，达到上限时开始锁定。
func (l *Limiter) Fail() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recordLocked(l.now())
}

// Reserve 原子地检查并占用一个名额：被锁定时返回 ok=false，否则记一次失败并返回它的编号。
// 窗口内第 max 次预占会被放行，同时开始锁定，之后的请求被拒绝。
// 凭据正确时调用 Reset 清零；因为超时、数据库错误等与密码无关的原因提前结束时调用 Undo 归还名额。
func (l *Limiter) Reserve() (id uint64, ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if ok, retry := l.checkLocked(now); !ok {
		return 0, false, retry
	}
	return l.recordLocked(now), true, 0
}

// Undo 归还 Reserve 占用的名额。名额已因窗口滑动、锁定到期或 Reset 失效时什么也不做。
// 归还后失败数低于上限，则解除锁定。
//
// 锁定期间失败记录保留不清，到期时才清零，这是 Undo 能准确还原的前提：
// 否则攻击者让第 max 次请求在哈希信号量后面排队再取消，就能解除锁定并拿回一轮新的计数。
func (l *Limiter) Undo(id uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, e := range l.fails {
		if e.id == id {
			l.fails = append(l.fails[:i], l.fails[i+1:]...)
			if len(l.fails) < l.max {
				l.lockedTo = time.Time{}
			}
			return
		}
	}
}

// Reset 清空失败记录并解除锁定，凭据验证成功后调用。
func (l *Limiter) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fails = nil
	l.lockedTo = time.Time{}
}

// checkLocked 判断是否被锁定。锁定到期时清零失败记录，从头开始计数。
func (l *Limiter) checkLocked(now time.Time) (bool, time.Duration) {
	if l.lockedTo.IsZero() {
		return true, 0
	}
	if d := l.lockedTo.Sub(now); d > 0 {
		return false, d
	}
	l.fails = nil
	l.lockedTo = time.Time{}
	return true, 0
}

func (l *Limiter) recordLocked(now time.Time) uint64 {
	l.checkLocked(now) // 先让过期的锁定失效
	cutoff := now.Add(-l.window)
	kept := l.fails[:0]
	for _, e := range l.fails {
		if e.at.After(cutoff) {
			kept = append(kept, e)
		}
	}
	l.nextID++
	id := l.nextID
	l.fails = append(kept, entry{id: id, at: now})
	if len(l.fails) >= l.max && l.lockedTo.IsZero() {
		l.lockedTo = now.Add(l.lockout)
	}
	return id
}
