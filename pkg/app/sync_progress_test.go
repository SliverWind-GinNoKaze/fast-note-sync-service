package app

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestScopedProgressAndRestart(t *testing.T) {
	if j, err := newSyncJournal(""); err != nil || j != nil {
		t.Fatal("journal must be opt-in")
	}
	dir := t.TempDir()
	j, err := newSyncJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	var writers sync.WaitGroup
	for i := 0; i < 300; i++ {
		writers.Add(1)
		go func() {
			defer writers.Done()
			if _, err := j.head("1", "private vault", true); err != nil {
				t.Error(err)
			}
		}()
	}
	writers.Wait()
	h, err := j.head("1", "private vault", false)
	if err != nil || h.Seq != 300 {
		t.Fatal(h, err)
	}
	for _, scope := range [][2]string{{"2", "private vault"}, {"1", "other"}} {
		if other, err := j.head(scope[0], scope[1], false); err != nil || other.Seq != 0 {
			t.Fatal(other, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("reads should not allocate storage", err)
	}
	j2, err := newSyncJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := j2.head("1", "private vault", false)
	if err != nil || restored.Seq < h.Seq || restored.Epoch == h.Epoch {
		t.Fatal(restored, err)
	}
	next, err := j2.head("1", "private vault", true)
	if err != nil || next.Epoch == h.Epoch || next.Seq <= h.Seq {
		t.Fatal(next, err)
	}
	if err := os.WriteFile(filepath.Join(dir, entries[0].Name()), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	j3, err := newSyncJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j3.head("1", "private vault", true); err == nil {
		t.Fatal("corrupt reservation accepted")
	}
}

func TestBoundReceipt(t *testing.T) {
	var b, other receiptBook
	now := time.Now()
	issue := func() string { return b.issue("1", "a", "origin", "x.md", now) }
	if issue() != "" {
		t.Fatal("legacy client got a receipt")
	}
	b.watch("1", "a")
	other.watch("1", "a")
	token := issue()
	b.watch("1", "a")
	if token == "" {
		t.Fatal("missing token")
	}
	if _, ok := other.consume("1", "a", token, now); ok {
		t.Fatal("cross-device")
	}
	if _, ok := b.consume("2", "a", token, now); ok {
		t.Fatal("cross-account")
	}
	if _, ok := b.consume("1", "b", token, now); ok {
		t.Fatal("cross-vault")
	}
	if r, ok := b.consume("1", "a", token, now); !ok || r.origin != "origin" || r.path != "x.md" {
		t.Fatal(r)
	}
	if _, ok := b.consume("1", "a", token, now); ok {
		t.Fatal("replay")
	}
	if _, ok := b.consume("1", "a", issue(), now.Add(time.Hour)); ok {
		t.Fatal("expired")
	}
	token = issue()
	b.watch("1", "b")
	b.watch("1", "a")
	if _, ok := b.consume("1", "a", token, now); ok {
		t.Fatal("stale watch")
	}
	for i := 0; i < 1024; i++ {
		if issue() == "" {
			t.Fatal(i)
		}
	}
	if issue() != "" {
		t.Fatal("overflow")
	}
	if b.issue("1", "a", "origin", "x.md", now.Add(time.Hour)) == "" {
		t.Fatal("expired entries block new receipts")
	}
}

func TestReplayBoundary(t *testing.T) {
	j, err := newSyncJournal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < replayLimit+1; i++ {
		if _, err := j.head("a", "v", true, syncRevision{Kind: "file", Stamp: 99}); err != nil {
			t.Fatal(err)
		}
	}
	h, err := j.replay("a", "v", j.epoch, 1)
	if err != nil || h.Inventory || len(h.Changes) != replayLimit || h.Changes[0].Seq != 2 || h.Changes[replayLimit-1].Seq != h.Seq {
		t.Fatal(h, err)
	}
	for _, after := range []uint64{0, h.Seq + 1} {
		if r, _ := j.replay("a", "v", j.epoch, after); !r.Inventory || len(r.Changes) != 0 {
			t.Fatal(r)
		}
	}
	if r, _ := j.replay("a", "v", "stale", h.Seq); !r.Inventory {
		t.Fatal(r)
	}
	if r, _ := j.replay("a", "v", j.epoch, h.Seq); r.Inventory || len(r.Changes) != 0 {
		t.Fatal(r)
	}
	j.head("a", "v", true)
	if r, _ := j.replay("a", "v", j.epoch, h.Seq); !r.Inventory {
		t.Fatal(r)
	}
}
