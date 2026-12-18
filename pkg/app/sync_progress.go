package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

func progressID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type syncHead struct {
	Epoch string `json:"epoch"`
	Seq   uint64 `json:"seq"`
}

// One writer per directory. Reserve counters in blocks so a burst of small writes
// doesn't require an fsync per edit. Epoch changes after restart force inventory.
// This is a hint over the existing sync cursors, never a commit or a deletion log.
type syncJournal struct {
	dir, epoch string
	mu         sync.Mutex
	counters   map[[32]byte]uint64
}

func newSyncJournal(dir string) (*syncJournal, error) {
	if dir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return &syncJournal{dir: dir, epoch: progressID(), counters: make(map[[32]byte]uint64)}, nil
}

func (j *syncJournal) head(uid, vault string, advance bool) (syncHead, error) {
	key := sha256.Sum256([]byte(uid + "\x00" + vault))
	j.mu.Lock()
	defer j.mu.Unlock()
	n, ok := j.counters[key]
	if !ok {
		name := filepath.Join(j.dir, hex.EncodeToString(key[:])+".seq")
		b, err := os.ReadFile(name)
		if err == nil {
			n, err = strconv.ParseUint(string(b), 10, 53)
			if err != nil || n%256 != 0 {
				return syncHead{}, fmt.Errorf("invalid sync counter")
			}
		} else if !os.IsNotExist(err) {
			return syncHead{}, err
		}
	}
	if advance {
		if n%256 == 0 {
			if n+256 >= 1<<53 {
				return syncHead{}, fmt.Errorf("sync counter exhausted")
			}
			if err := j.reserve(key, n+256); err != nil {
				return syncHead{}, err
			}
		}
		n++
		j.counters[key] = n
	}
	return syncHead{j.epoch, n}, nil
}

func (j *syncJournal) reserve(key [32]byte, n uint64) error {
	f, err := os.CreateTemp(j.dir, ".reserve-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(strconv.FormatUint(n, 10))
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(j.dir, hex.EncodeToString(key[:])+".seq"))
}

type pendingReceipt struct {
	origin, path string
	until        time.Time
}

type receiptBook struct {
	mu         sync.Mutex
	uid, vault string
	pending    map[string]pendingReceipt
}

func (b *receiptBook) watch(uid, vault string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.uid != uid || b.vault != vault {
		b.uid, b.vault = uid, vault
		b.pending = make(map[string]pendingReceipt)
	}
}

func (b *receiptBook) watching(uid, vault string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return vault != "" && b.uid == uid && b.vault == vault
}

func (b *receiptBook) issue(uid, vault, origin, path string, now time.Time) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.uid != uid || b.vault != vault || vault == "" || path == "" || origin == "" {
		return ""
	}
	if len(b.pending) >= 1024 {
		for key, r := range b.pending {
			if !now.Before(r.until) {
				delete(b.pending, key)
			}
		}
		if len(b.pending) >= 1024 {
			return ""
		}
	}
	token := progressID()
	b.pending[token] = pendingReceipt{origin, path, now.Add(30 * time.Minute)}
	return token
}

func (b *receiptBook) consume(uid, vault, token string, now time.Time) (pendingReceipt, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.uid != uid || b.vault != vault {
		return pendingReceipt{}, false
	}
	r, ok := b.pending[token]
	delete(b.pending, token)
	return r, ok && now.Before(r.until)
}
