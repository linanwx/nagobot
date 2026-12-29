package tools

import (
	"time"

	"github.com/linanwx/nagobot/thread/msg"
)

// ThreadInfo is an alias for msg.ThreadInfo, exposed for consumers that import
// this package (manager/run) without needing to also import thread/msg.
type ThreadInfo = msg.ThreadInfo

// ToolCallRecord is an alias for msg.ToolCallRecord.
type ToolCallRecord = msg.ToolCallRecord

// SessionStatusInfo combines disk-side session metadata with thread state
// (when a thread is currently loaded for the session). All fields are
// optional — population depends on whether the session and/or thread exist.
type SessionStatusInfo struct {
	SessionKey    string      `json:"session_key"`
	Exists        bool        `json:"exists"` // session.jsonl exists on disk
	SessionDir    string      `json:"session_dir,omitempty"`
	Agent         string      `json:"agent,omitempty"` // from meta.json
	MessageCount  int         `json:"message_count,omitempty"`
	FileSizeBytes int64       `json:"file_size_bytes,omitempty"`
	LastModified  time.Time   `json:"last_modified,omitempty"`
	ThreadActive  bool        `json:"thread_active"`    // thread is currently in memory
	Thread        *ThreadInfo `json:"thread,omitempty"` // populated only when ThreadActive
}
