package tools

import "github.com/linanwx/nagobot/thread/msg"

// ThreadInfo is an alias for msg.ThreadInfo, exposed for consumers that import
// this package (manager/run) without needing to also import thread/msg.
type ThreadInfo = msg.ThreadInfo

// ToolCallRecord is an alias for msg.ToolCallRecord.
type ToolCallRecord = msg.ToolCallRecord
