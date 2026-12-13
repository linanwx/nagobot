---
note: "read_file on an audio file when the model has no audio input: delegate to the audioreader subagent. Line breaks are kept."
---
This is an audio file. You cannot listen to audio directly. Delegate to the audioreader subagent: call dispatch with to=subagent, agent='audioreader', a descriptive task_id (e.g. 'read-audio-<short-name>'), and a body that includes this audio file path followed by the user's question/context.
path: {{PATH}}
audioreader reads the audio from that path itself; the body MUST contain the path or it cannot proceed.
