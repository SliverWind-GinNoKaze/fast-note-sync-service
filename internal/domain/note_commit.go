package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

var (
	ErrOperationReused = errors.New("operation ID reused with a different payload")
	ErrPrecondition    = errors.New("note revision changed")
)

type NoteCommitRepository interface {
	CommitNote(ctx context.Context, uid int64, opID, expected string, note Note) (result *Note, replay bool, err error)
}

// ReadNoteRevision binds a write to the last state actually observed by a client.
// The server timestamp distinguishes a revert from the original revision.
func ReadNoteRevision(updated, mtime int64, content io.Reader) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%d:", updated, mtime)
	if _, err := io.Copy(h, content); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
