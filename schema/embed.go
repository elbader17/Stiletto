// Package schema exposes the editor schema to installed tools without a checkout.
package schema

import _ "embed"

//go:embed spider.json
var Spider string
