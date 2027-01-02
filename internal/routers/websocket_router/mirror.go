package websocket_router

import "strings"

// Only explicitly confirmed mirror pull rounds use source-wins semantics.
// Older clients send plain UUIDs and retain their original conflict policy.
func mirrorPull(context string) bool { return strings.HasPrefix(context, "mirror-v1-pull:") }
