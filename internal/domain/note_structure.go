package domain

import "context"

// A non-empty old path moves the source to an absent destination. An empty
// old path retires the current path. Neither command may resurrect a tombstone.
type NoteStructureRepository interface {
	CommitStructure(ctx context.Context, uid int64, opID, expected, oldPath string, target Note) (source, result *Note, replay bool, err error)
}
