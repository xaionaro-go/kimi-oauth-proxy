package models

import _ "embed"

// baseInstructions is codex 0.144.5's compiled-in system prompt, copied
// BYTE-IDENTICAL from codex-rs/models-manager/prompt.md (20903 bytes,
// sha256 ac8ae107a0d72fe3476b430afb161ea4e67da2e446d778aefc44828160559807).
// With config.base_instructions unset this IS codex's system prompt
// (codex-rs core/src/session/mod.rs:614-618), so the shim serves exactly
// what codex would use natively. Update this file when codex is
// upgraded and the source prompt changes.
//
//go:embed prompt.md
var baseInstructions string

// pinnedCodexVersion is the codex version the vendored prompt and the
// ModelInfo mapping were built against. A client_version differing from
// it warns once per process that the vendored data may be stale.
const pinnedCodexVersion = "0.144.5"
