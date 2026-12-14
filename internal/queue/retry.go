package queue

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gotd/td/tgerr"

	"mytgfs/internal/telegramstore"
)

// isConnInterrupted 判断错误是否来自传输层被上游打断。
func isConnInterrupted(err error) bool {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return true
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return true
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return true
	}
	return false
}

// backoff 计算第 n 次尝试后的等待时间：1s 起翻倍，封顶 1 分钟。
func backoff(attempt int) time.Duration {
	d := minBackoff
	for range max(attempt-1, 0) {
		d *= 2
		if d >= maxBackoff {
			return maxBackoff
		}
	}
	return d
}

// sleep 等待 d，返回 false 表示被取消。
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// permanentError 标记确定性失败：重放同样的参数也不会成功。
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent 把确定性错误标记成不重试。
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err: err}
}

// Retryable 判断错误是否值得重试。
func Retryable(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := errors.AsType[permanentError](err); ok {
		return false
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return false
	case errors.Is(err, telegramstore.ErrTooLarge):
		return false
	case telegramstore.IsChannelUnavailable(err):
		return false
	case telegramstore.IsMessageGone(err):
		return false
	case telegramstore.IsUploadStateError(err):
		return false
	}
	return true
}

// RetryAfter 从 FLOOD_WAIT / 429 里取出服务端要求的等待时间。
func RetryAfter(err error) (time.Duration, bool) {
	e, ok := errors.AsType[*tgerr.Error](err)
	if !ok {
		return 0, false
	}
	secs := 0
	for _, prefix := range []string{"FLOOD_WAIT_", "SLOWMODE_WAIT_", "FLOOD_PREMIUM_WAIT_"} {
		if rest, found := strings.CutPrefix(e.Type, prefix); found {
			if n, perr := strconv.Atoi(rest); perr == nil {
				secs = n
			}
			break
		}
	}
	if secs == 0 && e.Code != 429 {
		return 0, false
	}
	if secs == 0 {
		secs = 5
	}
	d := time.Duration(secs) * time.Second
	return min(d, maxFloodWait), true
}
