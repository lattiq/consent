// Package openapi embeds the HTTP contract and the API reference page, so the server can serve
// them at /openapi.yaml and /docs with no files beside the binary.
//
// openapi.yaml is a copy of api/openapi.yaml, which stays the source of truth. The Docker build
// sees only backend/, so the copy has to live here. After changing the contract, run
// "go -C backend generate ./openapi"; a test fails while the two differ.
package openapi

import _ "embed"

//go:generate cp ../../api/openapi.yaml openapi.yaml

// Spec is the OpenAPI 3.1 document.
//
//go:embed openapi.yaml
var Spec []byte

// Page is the API reference page served at /docs. It loads Script and the Scalar renderer.
//
//go:embed docs.html
var Page []byte

// Script starts the reference. It is a file rather than inline so the page's
// Content-Security-Policy can forbid inline scripts.
//
//go:embed docs.js
var Script []byte
