// Package logo embeds the OpenCode mark the management plugin list shows for
// this plugin.
package logo

import (
	_ "embed"
	"encoding/base64"
)

//go:embed logo.svg
var svg []byte

// URL carries the logo inside the plugin instead of pointing at a web URL.
// The management panel uses metadata.Logo directly as an <img src>, so a data
// URL renders without any network request and cannot fail when GitHub is
// unreachable or the file is moved in the repository.
//
// The SVG must be base64-encoded rather than inlined: the host HTML-escapes
// registration metadata (html.EscapeString), which would turn the <, >, &, "
// and ' in raw SVG markup into entities and corrupt the image. Base64 output
// contains none of those characters.
var URL = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(svg)
