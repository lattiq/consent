// Package content embeds the shipped content the binary needs without a checkout: the
// mandatory, optional and validity labels and the message templates in every language.
// Notice templates are not embedded; a fiduciary's config names its own notice files.
package content

import "embed"

// FS holds labels.yaml and messages/<lang>/<template>.txt.
//
//go:embed labels.yaml messages
var FS embed.FS
