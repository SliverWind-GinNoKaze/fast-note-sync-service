package app

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"time"

	"go.uber.org/zap"
)

func (w *WebsocketServer) registerProgress() {
	j, err := newSyncJournal(os.Getenv("FNS_SYNC_JOURNAL_DIR"))
	if err != nil {
		log(LogWarn, "Sync sequence unavailable", zap.Error(err))
	}
	w.journal = j
	w.Use("SyncWatch", w.syncWatch)
	w.Use("SyncChunk", w.chunkRequest)
	w.Use("SyncApplied", w.syncApplied)
}

// A single counter covers all resource kinds. Do not expose aggregate activity
// to restricted clients. Legacy clients remain on their normal protocol.
func (c *WebsocketClient) progressAllowed() bool {
	if c.getUser() == nil || c.GetVaults() != "" {
		return false
	}
	for _, perm := range []string{"note_r", "file_r", "config_r"} {
		if !VerifyPermissions(c.GetScope(), "ws", c.ClientType(), perm) {
			return false
		}
	}
	return true
}

type progressRequest struct {
	Window   bool   `json:"window"`
	Replay   bool   `json:"replay"`
	Epoch    string `json:"epoch"`
	After    uint64 `json:"after"`
	Vault    string `json:"vault"`
	Sequence bool   `json:"sequence"`
	Receipt  string `json:"receipt"`
}

func (c *WebsocketClient) progressRequest(msg *WebSocketMessage) (progressRequest, bool) {
	var p progressRequest
	if len(msg.Data) > 4096 || !c.progressAllowed() || json.Unmarshal(msg.Data, &p) != nil || p.Vault == "" {
		return p, false
	}
	return p, true
}

func (c *WebsocketClient) sendProgress(action, vault string, data any) {
	payload, err := json.Marshal(map[string]any{"code": 200, "status": true, "vault": vault, "data": data})
	if err == nil {
		c.sendMessage(append([]byte(action+"|"), payload...))
	}
}

func (w *WebsocketServer) syncWatch(c *WebsocketClient, msg *WebSocketMessage) {
	p, ok := c.progressRequest(msg)
	if !ok {
		return
	}
	uid := c.UserID()
	c.receipts.watch(uid, p.Vault)
	if p.Window {
		c.windows.enable()
	}
	if !p.Sequence || w.journal == nil {
		return
	}
	var head syncHead
	var err error
	if p.Replay {
		head, err = w.journal.replay(uid, p.Vault, p.Epoch, p.After)
	} else {
		head, err = w.journal.head(uid, p.Vault, false)
	}
	if err != nil {
		log(LogWarn, "Sync sequence read failed", zap.Error(err))
	} else {
		c.sendProgress("SyncHead", p.Vault, head)
	}
}

func (w *WebsocketServer) syncApplied(c *WebsocketClient, msg *WebSocketMessage) {
	p, ok := c.progressRequest(msg)
	if !ok {
		return
	}
	uid := c.UserID()
	r, ok := c.receipts.consume(uid, p.Vault, p.Receipt, time.Now())
	if !ok {
		return
	}
	for _, origin := range w.snapshotUserClients(uid, c.conn) {
		if origin.TraceID == r.origin && origin.UserID() == uid && origin.receipts.watching(uid, p.Vault) && origin.progressAllowed() {
			origin.sendProgress("SyncApplied", p.Vault, map[string]string{"path": r.path, "clientName": c.ClientName()})
			return
		}
	}
}

func (w *WebsocketServer) advanceProgress(uid string, vault any, action string, payload any) {
	v, ok := vault.(string)
	if w.journal == nil || !ok || v == "" {
		return
	}
	switch action {
	case "NoteSyncModify", "NoteSyncDelete", "NoteSyncRename", "FileSyncUpdate", "FileSyncDelete", "FileSyncRename",
		"FolderSyncModify", "FolderSyncDelete", "FolderSyncRename", "SettingSyncModify", "SettingSyncDelete", "SettingSyncClear":
		r := syncRevision{Kind: strings.ToLower(strings.SplitN(action, "Sync", 2)[0])}
		data := reflect.Indirect(reflect.ValueOf(payload))
		if data.IsValid() && data.Kind() == reflect.Struct {
			stamp := data.FieldByName("UpdatedTimestamp")
			if stamp.IsValid() && stamp.CanInt() {
				r.Stamp = stamp.Int()
			}
		}
		if _, err := w.journal.head(uid, v, true, r); err != nil {
			log(LogWarn, "Sync counter unavailable; normal sync remains active", zap.Error(err))
		}
	}
}

// Only negotiated live writes get a recipient-specific envelope. Never accept
// a path, origin, or device name supplied in an acknowledgement.
func (c *WebsocketClient) receiptFrame(target *WebsocketClient, uid, action string, content *Res, frame []byte) []byte {
	if target == c || (action != "NoteSyncModify" && action != "FileSyncUpdate" && action != "SettingSyncModify") ||
		len(frame) == 0 || frame[len(frame)-1] != '}' {
		return nil
	}
	vault, ok := any(content.Vault).(string)
	if !ok || !c.receipts.watching(uid, vault) || !target.receipts.watching(uid, vault) ||
		!c.progressAllowed() || !target.progressAllowed() {
		return nil
	}
	// DTOs live in the application layer above pkg/app. Avoid re-parsing note contents.
	data := reflect.Indirect(reflect.ValueOf(content.Data))
	if !data.IsValid() || data.Kind() != reflect.Struct {
		return nil
	}
	path := data.FieldByName("Path")
	if !path.IsValid() || path.Kind() != reflect.String {
		return nil
	}
	token := target.receipts.issue(uid, vault, c.TraceID, path.String(), time.Now())
	if token == "" {
		return nil
	}
	out := make([]byte, 0, len(frame)+64)
	out = append(out, frame[:len(frame)-1]...)
	return append(out, `,"receipt":"`+token+`"}`...)
}
