// Package stiletto embeds framework sources so an installed CLI can build a standalone spider.
package stiletto

import "embed"

//go:embed go.mod go.sum internal pkg schema stiletto-logo.jpeg
var Sources embed.FS
