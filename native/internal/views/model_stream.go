// Model · 流式正文：块快照、增量追加、封口与发布（只在主线程调用）。

package views

import (
	"slices"
)

// SetBlocks 整体替换当前会话的消息块（快照校准用）。
func (m *Model) SetBlocks(blocks []Block) {
	d := m.snapshot()
	if d == nil {
		return
	}
	d.Blocks = slices.Clone(blocks)
	m.publish(d)
}

// AppendChunk 把一段流式正文拼到 blockID 对应的正文块上。
//
// 语义：
//   - 目标块不存在时先登记为 KindText + StatusStreaming；
//   - 同一 blockID 连续拼接时只改 Live，不动块列表（因此虚拟列表的行不会重建，
//     markdown.Stream 也不会重新淡入）；
//   - 已封口（SealChunk、或块已被标成非流式状态）的块不再接受迟到增量，返回 false：
//     已结束的回合不能被后到的增量改写。
func (m *Model) AppendChunk(blockID, chunk string) bool {
	if blockID == "" || chunk == "" {
		return false
	}
	live := m.Live.Peek()
	if live.BlockID == blockID && !live.Done {
		m.Live.Set(Live{BlockID: blockID, Text: live.Text + chunk})
		return true
	}
	if m.sealed(blockID) {
		return false
	}
	m.ensureBlock(blockID, Block{ID: blockID, Kind: KindText, Status: StatusStreaming})
	m.Live.Set(Live{BlockID: blockID, Text: chunk})
	return true
}

// SealChunk 封口：把 Live 的文本写进正文块的 Body，块状态置为完成，
// Live 置为 Done。之后同一 blockID 的增量会被 AppendChunk 拒绝。
func (m *Model) SealChunk(blockID string) bool {
	live := m.Live.Peek()
	if live.BlockID != blockID || live.Done {
		return false
	}
	d := m.snapshot()
	if d == nil {
		return false
	}
	found := false
	for i := range d.Blocks {
		if d.Blocks[i].ID == blockID {
			d.Blocks[i].Body = live.Text
			d.Blocks[i].Status = StatusDone
			found = true
			break
		}
	}
	if !found {
		d.Blocks = append(d.Blocks, Block{ID: blockID, Kind: KindText, Status: StatusDone, Body: live.Text})
	}
	m.publish(d)
	m.Live.Set(Live{BlockID: blockID, Text: live.Text, Done: true})
	return true
}

// AbortChunk 结束一条流式正文但不写回完成态（停止或出错）：块保留已有文本并标成
// 停止/失败，之后的增量同样被拒绝。
func (m *Model) AbortChunk(blockID string, status BlockStatus) bool {
	live := m.Live.Peek()
	if live.BlockID != blockID || live.Done {
		return false
	}
	if status == StatusDone {
		status = StatusStopped
	}
	d := m.snapshot()
	if d == nil {
		return false
	}
	found := false
	for i := range d.Blocks {
		if d.Blocks[i].ID == blockID {
			d.Blocks[i].Body = live.Text
			d.Blocks[i].Status = status
			found = true
			break
		}
	}
	if !found {
		d.Blocks = append(d.Blocks, Block{ID: blockID, Kind: KindText, Status: status, Body: live.Text})
	}
	m.publish(d)
	m.Live.Set(Live{BlockID: blockID, Text: live.Text, Done: true})
	return true
}

// sealed 报告某个块是否已经封口（完成/失败/停止）：封口后不再接受增量。
func (m *Model) sealed(blockID string) bool {
	d := m.Detail.Peek()
	if d == nil {
		return false
	}
	for _, b := range d.Blocks {
		if b.ID == blockID {
			return b.Status != StatusPending && b.Status != StatusStreaming
		}
	}
	return false
}

// ensureBlock 在当前会话快照里登记一个块；已存在同名块时什么都不做。
func (m *Model) ensureBlock(blockID string, b Block) {
	d := m.snapshot()
	if d == nil {
		return
	}
	for _, have := range d.Blocks {
		if have.ID == blockID {
			return
		}
	}
	d.Blocks = append(d.Blocks, b)
	m.publish(d)
}

// snapshot 返回当前会话快照的副本（当前没有会话时返回 nil）。
func (m *Model) snapshot() *SessionDetail {
	if d := m.Detail.Peek(); d != nil {
		return d.clone()
	}
	id := m.Selected.Peek()
	if id == "" {
		return nil
	}
	if d, ok := m.details[id]; ok {
		return d.clone()
	}
	return &SessionDetail{ID: id}
}

// publish 把改好的快照放进缓存，并在它是当前会话时推给视图。
func (m *Model) publish(d *SessionDetail) {
	if d == nil {
		return
	}
	m.details[d.ID] = d
	if m.Selected.Peek() == d.ID {
		m.Detail.Set(d)
	}
}
