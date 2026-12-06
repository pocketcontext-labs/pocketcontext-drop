// Package assets embeds the application files that the single
// drop binary unpacks into its private cache before serving.
package assets

import "embed"

// Assets holds the built reader.
// Build the reader (ui/dist) before compiling.
//
//go:embed ui/dist
var Assets embed.FS

// Skill is the agent skill template that `drop skill` installs with this
// computer's absolute paths.
//
//go:embed skills/drop
var Skill embed.FS
