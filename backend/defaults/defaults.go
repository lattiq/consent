// Package defaults embeds defaults/dpdpa.yaml so the validator needs no filesystem.
package defaults

import _ "embed"

// DPDPA is defaults/dpdpa.yaml: policy defaults, child rules, languages, channels and notice checks.
//
//go:embed dpdpa.yaml
var DPDPA []byte
