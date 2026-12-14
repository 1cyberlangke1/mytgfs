package queue

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

// notifyDone 注册任务完成通知；finish 时关闭通道。
func (q *Queue) notifyDone(id int64) chan struct{} {
	q.waitMu.Lock()
	defer q.waitMu.Unlock()
	ch := make(chan struct{})
	q.waiters[id] = append(q.waiters[id], ch)
	return ch
}

func (q *Queue) notifyDoneClose(id int64) {
	q.waitMu.Lock()
	defer q.waitMu.Unlock()
	for _, ch := range q.waiters[id] {
		close(ch)
	}
	delete(q.waiters, id)
}

// removeWaiter 摘掉一个已经不再等待的通道。
func (q *Queue) removeWaiter(id int64, ch chan struct{}) {
	q.waitMu.Lock()
	defer q.waitMu.Unlock()
	list := q.waiters[id]
	if i := slices.Index(list, ch); i >= 0 {
		list = slices.Delete(list, i, i+1)
	}
	if len(list) == 0 {
		delete(q.waiters, id)
		return
	}
	q.waiters[id] = list
}

// Wait 等待任务到达终态（done/failed/cancelled）。
//
// 输入：ctx 取消；id 任务 ID
// 输出：done 为 nil；failed 返回任务错误；ctx 取消返回 ctx.Err()
// 预期：finish 关闭通知通道后立刻返回，无轮询；任务记录已被清理（no rows）视为完成
func (q *Queue) Wait(ctx context.Context, id int64) error {
	var state, msg string
	err := q.db.QueryRowContext(ctx,
		`SELECT state, err FROM jobs WHERE id = ?`, id).Scan(&state, &msg)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	switch state {
	case stateDone, stateCancelled:
		return nil
	case stateFailed:
		return errors.New(msg)
	}

	ch := q.notifyDone(id)
	defer q.removeWaiter(id, ch)
	err = q.db.QueryRowContext(ctx,
		`SELECT state, err FROM jobs WHERE id = ?`, id).Scan(&state, &msg)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	switch state {
	case stateDone, stateCancelled:
		return nil
	case stateFailed:
		return errors.New(msg)
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ch:
	}

	err = q.db.QueryRowContext(ctx,
		`SELECT state, err FROM jobs WHERE id = ?`, id).Scan(&state, &msg)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if state == stateFailed {
		return errors.New(msg)
	}
	return nil
}
