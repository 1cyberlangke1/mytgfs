package index

// 节点写入、移动、子树删除与批量事务替换。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// PutNode 写入或覆盖一个节点。
//
// 输入：n 节点（Path 为空时按父目录与名字推导）
// 输出：error
// 预期：
//   - 同 id 覆盖；同 (parent_id, name) 上的旧行被顶掉，避免旧记录挡住新消息
//   - 覆盖同名旧子树与写入新节点在单个事务内原子完成
//   - 父节点不存在时推导失败并报错，防止写出无根路径
func (i *Index) PutNode(ctx context.Context, n Node) error {
	return i.tx(ctx, func(tx *sql.Tx) error {
		return putNodeTx(ctx, tx, n)
	})
}

// CommitUploadedNode 在单个事务内原子完成旧节点删除、新节点写入与 pending_done 清理。
//
// 输入：oldID 需删除的旧节点消息号（<=0 或等于 n.ID 时跳过）；n 新节点；
// pendingDonePath 需清理的 pending_done 路径（空串时跳过）
// 输出：error（任一步失败整笔回滚）
// 预期：把原本 3 次独立 WAL 提交合并为 1 次提交，降低写放大并保证崩溃一致性
func (i *Index) CommitUploadedNode(ctx context.Context, oldID int, n Node, pendingDonePath string) error {
	return i.tx(ctx, func(tx *sql.Tx) error {
		if oldID > 0 && oldID != n.ID {
			if _, err := tx.ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, oldID); err != nil {
				return err
			}
		}
		if err := putNodeTx(ctx, tx, n); err != nil {
			return err
		}
		if pendingDonePath != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM pending_done WHERE path = ?`, pendingDonePath); err != nil {
				return err
			}
		}
		return nil
	})
}

func putNodeTx(ctx context.Context, tx *sql.Tx, n Node) error {
	isDir := 0
	if n.IsDir {
		isDir = 1
	}
	p := n.Path
	if p == "" {
		var err error
		p, err = derivePathFrom(ctx, tx, n.ParentID, n.Name)
		if err != nil {
			return err
		}
	}
	// INSERT OR REPLACE 命中 (parent_id,name) 唯一索引时会静默删掉旧行：
	// 旧行若是目录，它的子节点会全部变成孤儿（parent_id 指向已消失的节点）。
	// 先把同名旧子树整棵删掉，行为与文件系统的「覆盖」一致
	var oldID int
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM nodes WHERE parent_id = ? AND name = ? AND id <> ? LIMIT 1`,
		n.ParentID, n.Name, n.ID).Scan(&oldID)
	switch {
	case err == nil:
		ids, serr := subtreeIDsFrom(ctx, tx, oldID)
		if serr != nil {
			return serr
		}
		if len(ids) > 0 {
			if derr := deleteIDsTx(ctx, tx, ids); derr != nil {
				return derr
			}
		}
	case errors.Is(err, sql.ErrNoRows):
	default:
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT OR REPLACE INTO nodes(id, parent_id, name, is_dir, path, document_id, access_hash, file_reference, size, mtime, sha256, thumb)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.ID, n.ParentID, n.Name, isDir, p, n.DocumentID, n.AccessHash,
		n.FileReference, n.Size, n.Mtime, n.Sha256, n.Thumb)
	return err
}

// derivePath 由父目录与名字推出完整路径。
//
// 输入：parentID 父节点消息号（0 表示卷根）；name 节点名
// 输出："/a/b" 形式路径
// 预期：只查标量 path 列，不扫描 BLOB；父节点不存在时报错，避免写出无根路径
func (i *Index) derivePath(ctx context.Context, parentID int, name string) (string, error) {
	return derivePathFrom(ctx, i.db, parentID, name)
}

func derivePathFrom(ctx context.Context, q rowQuerier, parentID int, name string) (string, error) {
	if parentID == 0 {
		return "/" + name, nil
	}
	var parentPath string
	err := q.QueryRowContext(ctx, `SELECT path FROM nodes WHERE id = ?`, parentID).Scan(&parentPath)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("index: parent node %d not found", parentID)
	}
	if err != nil {
		return "", err
	}
	return joinPath(parentPath, name), nil
}

// MoveNode 把节点改名或换父目录，并同步整棵子树的派生路径。
//
// 输入：id 节点消息号；newParent 新父目录消息号（0 表示卷根）；newName 新名字
// 输出：旧路径、新路径、error
// 预期：
//   - 全部校验与更新在单个事务内完成，消除并发 TOCTOU
//   - 子树路径用按 rune 计数的一次前缀替换更新，兼容中文与非 ASCII 目录名
//   - 目录不能移进自己的子树；兄弟目录已有同名节点时报错
func (i *Index) MoveNode(ctx context.Context, id, newParent int, newName string) (string, string, error) {
	if id <= 0 {
		return "", "", fmt.Errorf("index: node %d not found", id)
	}
	if newParent == id {
		return "", "", errors.New("index: cannot move node into itself")
	}
	var oldPath, newPath string
	err := i.tx(ctx, func(tx *sql.Tx) error {
		n, err := scanNode(tx.QueryRowContext(ctx, `SELECT `+nodeColumns+` FROM nodes WHERE id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("index: node %d not found", id)
		}
		if err != nil {
			return err
		}
		if n.IsDir {
			inside, err := isDescendantFrom(ctx, tx, id, newParent)
			if err != nil {
				return err
			}
			if inside {
				return errors.New("index: cannot move directory into its subtree")
			}
		}
		var existingID int
		err = tx.QueryRowContext(ctx, `SELECT id FROM nodes WHERE parent_id = ? AND name = ?`, newParent, newName).Scan(&existingID)
		if err == nil && existingID != id {
			return fmt.Errorf("index: name %q already exists", newName)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		derived, err := derivePathFrom(ctx, tx, newParent, newName)
		if err != nil {
			return err
		}
		oldPath = n.Path
		newPath = derived
		if _, err := tx.ExecContext(ctx,
			`UPDATE nodes SET parent_id = ?, name = ?, path = ? WHERE id = ?`,
			newParent, newName, newPath, id); err != nil {
			return err
		}
		if newPath == oldPath {
			return nil
		}
		lo, hi := pathPrefixRange(oldPath + "/")
		_, err = tx.ExecContext(ctx,
			`UPDATE nodes SET path = ? || substr(path, ?) WHERE path >= ? AND path < ?`,
			newPath, utf8.RuneCountInString(oldPath)+1, lo, hi)
		return err
	})
	if err != nil {
		return oldPath, oldPath, err
	}
	return oldPath, newPath, nil
}

// IsDescendant 判断 id 是否落在 ancestorID 的子树里（含自己）。
//
// 输入：ancestorID 目录消息号；id 待判定节点
// 输出：true 表示 id 是 ancestorID 自己或其后代；error
// 预期：沿 parent_id 上溯（仅查标量 parent_id，不读 BLOB），带 visited 防成环；上溯到卷根即停止
func (i *Index) IsDescendant(ctx context.Context, ancestorID, id int) (bool, error) {
	return isDescendantFrom(ctx, i.db, ancestorID, id)
}

func isDescendantFrom(ctx context.Context, q rowQuerier, ancestorID, id int) (bool, error) {
	if ancestorID <= 0 {
		return true, nil
	}
	cur := id
	seen := map[int]bool{}
	for cur > 0 {
		if cur == ancestorID {
			return true, nil
		}
		if seen[cur] {
			return false, nil
		}
		seen[cur] = true
		var parentID int
		err := q.QueryRowContext(ctx, `SELECT parent_id FROM nodes WHERE id = ?`, cur).Scan(&parentID)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		cur = parentID
	}
	return false, nil
}

// SubtreeIDs 返回节点自己与全部后代的节点消息号。
//
// 输入：id 根节点消息号
// 输出：节点号列表（含自己）
func (i *Index) SubtreeIDs(ctx context.Context, id int) ([]int, error) {
	return subtreeIDsFrom(ctx, i.db, id)
}

func subtreeIDsFrom(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, id int) ([]int, error) {
	rows, err := q.QueryContext(ctx, `
WITH RECURSIVE sub(id) AS (
	SELECT id FROM nodes WHERE id = ?
	UNION
	SELECT n.id FROM nodes n JOIN sub s ON n.parent_id = s.id
)
SELECT id FROM sub`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func deleteIDsTx(ctx context.Context, tx *sql.Tx, ids []int) error {
	// 一条 IN 删除，避免大子树逐行往返
	for chunk := range slices.Chunk(ids, 400) {
		args := make([]any, len(chunk))
		for j, v := range chunk {
			args[j] = v
		}
		placeholder := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM nodes WHERE id IN (`+placeholder+`)`, args...); err != nil {
			return err
		}
	}
	return nil
}

// DeleteSubtree 删除节点与其全部后代，返回被删的消息号供远端删除。
//
// 输入：id 节点消息号
// 输出：被删节点号；error
func (i *Index) DeleteSubtree(ctx context.Context, id int) ([]int, error) {
	var ids []int
	if err := i.tx(ctx, func(tx *sql.Tx) error {
		var err error
		ids, err = subtreeIDsFrom(ctx, tx, id)
		if err != nil || len(ids) == 0 {
			return err
		}
		return deleteIDsTx(ctx, tx, ids)
	}); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return ids, nil
}

// DeleteNode 删除单个节点。
func (i *Index) DeleteNode(ctx context.Context, id int) error {
	if id <= 0 {
		return nil
	}
	if _, err := i.db.ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, id); err != nil {
		return err
	}
	i.rev.Add(1)
	return nil
}

// ClearNodes 清空节点表。
//
// 输入：ctx
// 输出：error
// 预期：只删本地缓存；远端消息一条都不动
func (i *Index) ClearNodes(ctx context.Context) error {
	if _, err := i.db.ExecContext(ctx, `DELETE FROM nodes`); err != nil {
		return err
	}
	i.rev.Add(1)
	return nil
}

const (
	replaceNodesBatchSize      = 64
	replaceNodesColumns        = 12
	replaceNodesInsertPrefix   = `INSERT INTO nodes(id, parent_id, name, is_dir, path, document_id, access_hash, file_reference, size, mtime, sha256, thumb) VALUES `
	replaceNodesRowPlaceholder = `(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
)

func buildReplaceNodesSQL(rows int) string {
	var b strings.Builder
	b.Grow(len(replaceNodesInsertPrefix) + rows*(len(replaceNodesRowPlaceholder)+1))
	b.WriteString(replaceNodesInsertPrefix)
	for j := range rows {
		if j > 0 {
			b.WriteByte(',')
		}
		b.WriteString(replaceNodesRowPlaceholder)
	}
	return b.String()
}

func appendNodeArgs(args []any, n Node) []any {
	isDir := 0
	if n.IsDir {
		isDir = 1
	}
	return append(args,
		n.ID, n.ParentID, n.Name, isDir, n.Path, n.DocumentID, n.AccessHash,
		n.FileReference, n.Size, n.Mtime, n.Sha256, n.Thumb)
}

// ReplaceAllNodes 在单个事务内清空节点表并批量写入全部节点。
//
// 输入：ctx；nodes 全量节点（Path 已预先计算完毕）
// 输出：error（失败时事务回滚，保留原有索引）
func (i *Index) ReplaceAllNodes(ctx context.Context, nodes []Node) error {
	return i.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM nodes`); err != nil {
			return err
		}
		if len(nodes) == 0 {
			return nil
		}
		batchCap := min(len(nodes), replaceNodesBatchSize)
		args := make([]any, 0, batchCap*replaceNodesColumns)

		var fullStmt *sql.Stmt
		if len(nodes) >= replaceNodesBatchSize {
			var err error
			fullStmt, err = tx.PrepareContext(ctx, buildReplaceNodesSQL(replaceNodesBatchSize))
			if err != nil {
				return err
			}
			defer fullStmt.Close()
		}

		for chunk := range slices.Chunk(nodes, replaceNodesBatchSize) {
			args = args[:0]
			for _, n := range chunk {
				args = appendNodeArgs(args, n)
			}
			if len(chunk) == replaceNodesBatchSize {
				if _, err := fullStmt.ExecContext(ctx, args...); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, buildReplaceNodesSQL(len(chunk)), args...); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// tx 在一个事务里执行 fn，提交成功后递增节点写版本号。
func (i *Index) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	t, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(t); err != nil {
		_ = t.Rollback()
		return err
	}
	if err := t.Commit(); err != nil {
		return err
	}
	i.rev.Add(1)
	return nil
}
