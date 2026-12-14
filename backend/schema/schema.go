// Package schema embeds the config file schema so the validator needs no filesystem.
package schema

import _ "embed"

// Config is schema/config.schema.json, JSON Schema 2020-12.
//
//go:embed config.schema.json
var Config []byte
