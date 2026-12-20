package main

import (
	_ "embed"
	"encoding/base64"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// icon.png is a small web/trustant-logo.svg, which this module cannot embed: the
// icon agents such as Claude Desktop show next to the server.
//
//go:embed icon.png
var iconPNG []byte

func serverIcons() []mcp.Icon {
	return []mcp.Icon{{
		Source:   "data:image/png;base64," + base64.StdEncoding.EncodeToString(iconPNG),
		MIMEType: "image/png",
		Sizes:    []string{"50x50"},
	}}
}
