package index

// 节点表：远端父指针模型的本地物化。
//
// 每个节点对应频道里的一条消息，id 就是消息号；名字与父消息号写在节点自己的
// 消息里，本地 path 只是派生缓存，改名/移动时用单条 SQL 前缀替换刷新子树。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// nodesSchema 建表语句。
//
// parent_id = 0 表示卷根下的节点；卷根本身不是节点，不占消息。
const nodesSchema = `
CREATE TABLE IF NOT EXISTS nodes (
	id INTEGER PRIMARY KEY,
	parent_id INTEGER NOT NULL,
	name TEXT NOT NULL,
	is_dir INTEGER NOT NULL,
	path TEXT NOT NULL,
	document_id INTEGER NOT NULL DEFAULT 0,
	access_hash INTEGER NOT NULL DEFAULT 0,
	file_reference BLOB,
	size INTEGER NOT NULL DEFAULT 0,
	mtime INTEGER NOT NULL DEFAULT 0,
	sha256 TEXT NOT NULL DEFAULT '',
	thumb BLOB
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_nodes_name ON nodes(parent_id, name);
CREATE INDEX IF NOT EXISTS idx_nodes_path ON nodes(path);
CREATE INDEX IF NOT EXISTS idx_nodes_children ON nodes(parent_id, is_dir DESC, name);
CREATE INDEX IF NOT EXISTS idx_nodes_content ON nodes(size, sha256) WHERE is_dir = 0;
CREATE INDEX IF NOT EXISTS idx_nodes_doc ON nodes(document_id) WHERE is_dir = 0;
CREATE INDEX IF NOT EXISTS idx_nodes_stats ON nodes(is_dir, size);
`

// Node 是一个文件或目录节点。
type Node struct {
	// ID 是节点自己的消息号。
	ID int
	// ParentID 是父目录消息号，卷根下的节点为 0。
	ParentID int
	Name     string
	IsDir    bool
	// Path 是按父子关系推导出来的卷内绝对路径。
	Path          string
	DocumentID    int64
	AccessHash    int64
	FileReference []byte
	Size          int64
	Mtime         int64
	Sha256        string
	// Thumb 是视频/图片的 stripped 缩略图展开后的 JPEG（nil 表示没有）。
	// 与消息一起免费到达，封面展示零网络请求。
	Thumb []byte
}

// ensureNodes 建节点表；Open 时调用。
// 旧库没有 thumb 列：ALTER 补上，已有数据不受影响。
func (i *Index) ensureNodes(ctx context.Context) error {
	if _, err := i.db.ExecContext(ctx, nodesSchema); err != nil {
		return err
	}
	rows, err := i.db.QueryContext(ctx, `PRAGMA table_info(nodes)`)
	if err != nil {
		return err
	}
	hasThumb := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "thumb" {
			hasThumb = true
		}
	}
	rows.Close()
	if !hasThumb {
		if _, err := i.db.ExecContext(ctx, `ALTER TABLE nodes ADD COLUMN thumb BLOB`); err != nil {
			return err
		}
	}
	return nil
}

// nodeColumns 是节点查询的固定列顺序。
const nodeColumns = `id, parent_id, name, is_dir, path, document_id, access_hash, file_reference, size, mtime, sha256, thumb`

// nodeColumnsLight 是轻量节点查询的列顺序：去掉 file_reference 与 thumb 两个 BLOB 列。
//
// 输入：无
// 输出：列清单常量
// 预期：Children/Child/ListPrefix 的现有调用方只用标量字段（名字/大小/时间/ID/IsDir），
// 不读这两个 BLOB；需要 BLOB 的调用方走 NodeByID/NodeByPath（全列）。轻量行返回的
// Node.FileReference 与 Node.Thumb 恒为 nil，调用方不得把轻量结果当全量节点写回 PutNode。
const nodeColumnsLight = `id, parent_id, name, is_dir, path, document_id, access_hash, size, mtime, sha256`

// scanNode 把一行扫进 Node。
// collectNodes 把查询结果逐行解析成节点列表。
//
// 输入：rows 已执行的查询，列顺序同 nodeColumns
// 输出：按查询顺序排列的节点；扫描或遍历出错时返回 error
// 预期：调用方负责 rows.Close()；这里只负责扫描与收集
func collectNodes(rows *sql.Rows) ([]Node, error) {
	var out []Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func scanNode(sc interface{ Scan(...any) error }) (Node, error) {
	var n Node
	var isDir int
	err := sc.Scan(&n.ID, &n.ParentID, &n.Name, &isDir, &n.Path,
		&n.DocumentID, &n.AccessHash, &n.FileReference, &n.Size, &n.Mtime, &n.Sha256, &n.Thumb)
	n.IsDir = isDir != 0
	return n, err
}

// scanNodeLight 把轻量列扫进 Node，FileReference 与 Thumb 保持 nil。
//
// 输入：sc 列顺序同 nodeColumnsLight 的行
// 输出：标量字段完整的 Node；扫描出错时同时返回 error
// 预期：与 scanNode 的区别只有列清单，见 nodeColumnsLight 的注释
func scanNodeLight(sc interface{ Scan(...any) error }) (Node, error) {
	var n Node
	var isDir int
	err := sc.Scan(&n.ID, &n.ParentID, &n.Name, &isDir, &n.Path,
		&n.DocumentID, &n.AccessHash, &n.Size, &n.Mtime, &n.Sha256)
	n.IsDir = isDir != 0
	return n, err
}

// collectNodesLight 收集轻量查询结果，语义同 collectNodes。
//
// 输入：rows 已执行的轻量查询，列顺序同 nodeColumnsLight
// 输出：按查询顺序排列的节点；FileReference 与 Thumb 为 nil
// 预期：调用方负责 rows.Close()
func collectNodesLight(rows *sql.Rows) ([]Node, error) {
	var out []Node
	for rows.Next() {
		n, err := scanNodeLight(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// NodeByID 按节点消息号查询。
//
// 输入：ctx；id 消息号
// 输出：节点、是否存在、error
// 预期：id<=0 直接返回不存在，不查库
func (i *Index) NodeByID(ctx context.Context, id int) (Node, bool, error) {
	if id <= 0 {
		return Node{}, false, nil
	}
	row := i.db.QueryRowContext(ctx, `SELECT `+nodeColumns+` FROM nodes WHERE id = ?`, id)
	n, err := scanNode(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Node{}, false, nil
	}
	if err != nil {
		return Node{}, false, err
	}
	return n, true, nil
}

// NodeByPath 按派生路径查询。
func (i *Index) NodeByPath(ctx context.Context, p string) (Node, bool, error) {
	row := i.db.QueryRowContext(ctx, `SELECT `+nodeColumns+` FROM nodes WHERE path = ?`, cleanPath(p))
	n, err := scanNode(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Node{}, false, nil
	}
	if err != nil {
		return Node{}, false, err
	}
	return n, true, nil
}

// Child 在父目录下按名字找直接子项。
//
// 输入：ctx；parentID 父目录消息号；name 直接子项名
// 输出：轻量节点（FileReference 与 Thumb 为 nil，见 nodeColumnsLight）、是否存在、error
// 预期：现有调用方只用 ID/IsDir 做存在性判定；需要 BLOB 时改用 NodeByID/NodeByPath
func (i *Index) Child(ctx context.Context, parentID int, name string) (Node, bool, error) {
	row := i.db.QueryRowContext(ctx, `SELECT `+nodeColumnsLight+` FROM nodes WHERE parent_id = ? AND name = ?`, parentID, name)
	n, err := scanNodeLight(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Node{}, false, nil
	}
	if err != nil {
		return Node{}, false, err
	}
	return n, true, nil
}

// Children 列出父目录的直接子项，按目录优先、名字升序。
//
// 输入：ctx；parentID 父目录消息号（0 表示卷根）
// 输出：轻量直接子项（FileReference 与 Thumb 为 nil，见 nodeColumnsLight）
// 预期：现有调用方只用条数或 Name/IsDir/Size/Mtime 渲染目录项，不读 BLOB 列
func (i *Index) Children(ctx context.Context, parentID int) ([]Node, error) {
	rows, err := i.db.QueryContext(ctx, `SELECT `+nodeColumnsLight+`
FROM nodes WHERE parent_id = ? ORDER BY is_dir DESC, name`, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectNodesLight(rows)
}

// PutNode 写入或覆盖一个节点。
//
// 输入：n 节点（Path 为空时按父目录与名字推导）
// 输出：error
// 预期：
//   - 同 id 覆盖；同 (parent_id, name) 上的旧行被顶掉，避免旧记录挡住新消息
//   - 父节点不存在时推导失败并报错，防止写出无根路径
func (i *Index) PutNode(ctx context.Context, n Node) error {
	p := n.Path
	if p == "" {
		var err error
		p, err = i.derivePath(ctx, n.ParentID, n.Name)
		if err != nil {
			return err
		}
	}
	isDir := 0
	if n.IsDir {
		isDir = 1
	}
	// INSERT OR REPLACE 命中 (parent_id,name) 唯一索引时会静默删掉旧行：
	// 旧行若是目录，它的子节点会全部变成孤儿（parent_id 指向已消失的节点）。
	// 先把同名旧子树整棵删掉，行为与文件系统的「覆盖」一致
	var oldID int
	err := i.db.QueryRowContext(ctx,
		`SELECT id FROM nodes WHERE parent_id = ? AND name = ? AND id <> ? LIMIT 1`,
		n.ParentID, n.Name, n.ID).Scan(&oldID)
	switch {
	case err == nil:
		if _, derr := i.DeleteSubtree(ctx, oldID); derr != nil {
			return derr
		}
	case errors.Is(err, sql.ErrNoRows):
	default:
		return err
	}
	_, err = i.db.ExecContext(ctx, `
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
// 预期：父节点不存在时报错，避免写出无根路径
func (i *Index) derivePath(ctx context.Context, parentID int, name string) (string, error) {
	if parentID == 0 {
		return "/" + name, nil
	}
	parent, ok, err := i.NodeByID(ctx, parentID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("index: parent node %d not found", parentID)
	}
	return joinPath(parent.Path, name), nil
}

// MoveNode 把节点改名或换父目录，并同步整棵子树的派生路径。
//
// 输入：id 节点消息号；newParent 新父目录消息号（0 表示卷根）；newName 新名字
// 输出：旧路径、新路径、error
// 预期：
//   - 子树路径用一次前缀替换更新，与文件数量无关
//   - 目录不能移进自己的子树；兄弟目录已有同名节点时报错
func (i *Index) MoveNode(ctx context.Context, id, newParent int, newName string) (string, string, error) {
	n, ok, err := i.NodeByID(ctx, id)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "", "", fmt.Errorf("index: node %d not found", id)
	}
	if newParent == id {
		return "", "", errors.New("index: cannot move node into itself")
	}
	if n.IsDir {
		inside, err := i.IsDescendant(ctx, id, newParent)
		if err != nil {
			return "", "", err
		}
		if inside {
			return "", "", errors.New("index: cannot move directory into its subtree")
		}
	}
	if existing, busy, err := i.Child(ctx, newParent, newName); err != nil {
		return "", "", err
	} else if busy && existing.ID != id {
		return "", "", fmt.Errorf("index: name %q already exists", newName)
	}
	newPath, err := i.derivePath(ctx, newParent, newName)
	if err != nil {
		return "", "", err
	}
	oldPath := n.Path
	err = i.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`UPDATE nodes SET parent_id = ?, name = ?, path = ? WHERE id = ?`,
			newParent, newName, newPath, id); err != nil {
			return err
		}
		if newPath == oldPath {
			return nil
		}
		lo, hi := pathPrefixRange(oldPath + "/")
		_, err := tx.ExecContext(ctx,
			`UPDATE nodes SET path = ? || substr(path, ?) WHERE path >= ? AND path < ?`,
			newPath, len(oldPath)+1, lo, hi)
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
// 预期：沿 parent_id 上溯，带 visited 防成环；上溯到卷根即停止
func (i *Index) IsDescendant(ctx context.Context, ancestorID, id int) (bool, error) {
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
		n, ok, err := i.NodeByID(ctx, cur)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
		cur = n.ParentID
	}
	return false, nil
}

// SubtreeIDs 返回节点自己与全部后代的节点消息号。
//
// 输入：id 根节点消息号
// 输出：节点号列表（含自己）
func (i *Index) SubtreeIDs(ctx context.Context, id int) ([]int, error) {
	rows, err := i.db.QueryContext(ctx, `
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

// DeleteSubtree 删除节点与其全部后代，返回被删的消息号供远端删除。
//
// 输入：id 节点消息号
// 输出：被删节点号；error
func (i *Index) DeleteSubtree(ctx context.Context, id int) ([]int, error) {
	ids, err := i.SubtreeIDs(ctx, id)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	if err := i.tx(ctx, func(tx *sql.Tx) error {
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
	}); err != nil {
		return nil, err
	}
	return ids, nil
}

// DeleteNode 删除单个节点。
func (i *Index) DeleteNode(ctx context.Context, id int) error {
	if id <= 0 {
		return nil
	}
	_, err := i.db.ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, id)
	return err
}

// AllNodes 返回节点表里的全部记录。
//
// 输入：ctx
// 输出：按路径升序的节点
// 预期：供对账与展示遍历，不访问远端
func (i *Index) AllNodes(ctx context.Context) ([]Node, error) {
	rows, err := i.db.QueryContext(ctx, `SELECT `+nodeColumns+` FROM nodes ORDER BY path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectNodes(rows)
}

// ClearNodes 清空节点表。
//
// 输入：ctx
// 输出：error
// 预期：只删本地缓存；远端消息一条都不动
func (i *Index) ClearNodes(ctx context.Context) error {
	_, err := i.db.ExecContext(ctx, `DELETE FROM nodes`)
	return err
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
		stmt, err := tx.PrepareContext(ctx, `
INSERT INTO nodes(id, parent_id, name, is_dir, path, document_id, access_hash, file_reference, size, mtime, sha256, thumb)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, n := range nodes {
			isDir := 0
			if n.IsDir {
				isDir = 1
			}
			if _, err := stmt.ExecContext(ctx,
				n.ID, n.ParentID, n.Name, isDir, n.Path, n.DocumentID, n.AccessHash,
				n.FileReference, n.Size, n.Mtime, n.Sha256, n.Thumb); err != nil {
				return err
			}
		}
		return nil
	})
}

// tx 在一个事务里执行 fn。
func (i *Index) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	t, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(t); err != nil {
		_ = t.Rollback()
		return err
	}
	return t.Commit()
}

// joinPath 拼父路径与名字。
func joinPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return parent + "/" + name
}

// subtreePrefix 返回 base 子树所有路径共有的前缀；根目录的前缀就是 "/"。
//
// 输入：已规整的绝对路径 base
// 输出：非根为 base+"/"，根为 "/"
// 预期：与 pathPrefixRange 配套，把「substr(path,1,len)=prefix」改写成范围谓词
func subtreePrefix(base string) string {
	if base == "/" {
		return "/"
	}
	return base + "/"
}

// pathPrefixRange 把路径前缀改写成可命中 idx_nodes_path 的半开范围 [lo, hi)。
//
// 输入：以 "/" 结尾的前缀（见 subtreePrefix）
// 输出：lo 为前缀本身，hi 为前缀最后一个字节加一（如 "/sub/" → "/sub0"）
// 预期：所有以 prefix 开头的路径恰好落在 [lo, hi) 内；兄弟伪前缀（"/subway"）被上界排除。
// 前缀最后一字节固定是 '/'，加一不会溢出到多字节字符边界之外。
func pathPrefixRange(prefix string) (string, string) {
	hi := []byte(prefix)
	hi[len(hi)-1]++
	return prefix, string(hi)
}

// cleanPath 规整成不带尾斜杠的绝对路径；根为 "/"。
func cleanPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	// TrimRight 一次去掉全部尾斜杠；只剩斜杠时结果为空串，按根处理
	p = strings.TrimRight(p, "/")
	if p == "" {
		return "/"
	}
	return p
}
