package tools

import (
	"context"

	"github.com/linanwx/nagobot/ctxfiles"
	"path/filepath"
	"strings"
)

type runtimeContextKey struct{}

// RuntimeContext carries lightweight per-run metadata for tools.
type RuntimeContext struct {
	SessionKey            string
	Workspace             string
	SessionDir            string
	SupportsVision        bool
	SupportsAudio         bool
	ImageReaderConfigured bool // true if an 'imagereader' agent is available
	AudioReaderConfigured bool // true if an 'audioreader' agent is available
	// ContextFiles is the session's bound context files and the model's
	// current view of each (nil when the agent does not read its context).
	ContextFiles *ctxfiles.Set
}

// WithRuntimeContext injects tool runtime metadata into context.
func WithRuntimeContext(ctx context.Context, rt RuntimeContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	rt.SessionKey = strings.TrimSpace(rt.SessionKey)
	rt.Workspace = strings.TrimSpace(rt.Workspace)
	if rt.Workspace != "" {
		if absPath, err := filepath.Abs(rt.Workspace); err == nil {
			rt.Workspace = absPath
		}
	}
	return context.WithValue(ctx, runtimeContextKey{}, rt)
}

// RuntimeContextFrom extracts tool runtime metadata from context.
func RuntimeContextFrom(ctx context.Context) RuntimeContext {
	if ctx == nil {
		return RuntimeContext{}
	}
	rt, _ := ctx.Value(runtimeContextKey{}).(RuntimeContext)
	rt.SessionKey = strings.TrimSpace(rt.SessionKey)
	rt.Workspace = strings.TrimSpace(rt.Workspace)
	if rt.Workspace != "" {
		if absPath, err := filepath.Abs(rt.Workspace); err == nil {
			rt.Workspace = absPath
		}
	}
	return rt
}
