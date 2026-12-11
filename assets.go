// Package guildbotics holds the repository's files that the Go build embeds,
// as go:embed reads only files below the package's own directory. It imports
// no package of the module, so every package may import it.
package guildbotics

import "embed"

// Assets are the files the Rust build embeds too, at their repository paths.
//
//go:embed skills/guildbotics/SKILL.md
//go:embed guildbotics/templates/locales
//go:embed guildbotics/templates/member/reference.md guildbotics/templates/member/catalog.json guildbotics/templates/member/grammar.json
//go:embed crates/gb-member/src/baseline-policy.txt
//go:embed guildbotics/templates/environment/cli_provision.json
//go:embed hub-update.json
//go:embed crates/gb-server/src/client/runner-loop.ps1 crates/gb-server/src/client/runner-service.ps1
//go:embed crates/gb-environment/src/language_aliases.json
var Assets embed.FS
