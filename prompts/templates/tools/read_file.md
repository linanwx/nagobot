---
note: "read_file tool. The body is the tool description; `params` are the parameter descriptions by dotted path. Types, enums and required lists stay in code."
params:
  limit: "Maximum number of lines to return. Can be omitted (reads up to 2000 lines). Ignored when tail is set."
  offset: "Starting line number (1-based). Can be omitted to start from the beginning. Ignored when tail is set."
  path: "The path to the file to read."
  tail: "Read the last N lines of the file. When set, offset and limit are ignored."
---
Read a file. Automatically detects file type: text files are returned with line numbers and pagination; images and audio files are loaded directly if the model supports them, or return instructions to delegate to `imagereader`/`audioreader`; PDFs return extraction instructions; other binary files return an error. Use `tail` to read the last N lines of a text file (`offset` and `limit` are ignored when `tail` is set). `read_file` has special behavior for context files listed under `context_files` in a wake: subsequent reads return either unchanged or a diff since your last read.
