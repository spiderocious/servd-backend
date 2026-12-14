package mail

import (
	"embed"
	"io/fs"
)

// Email images (logo, app icon, and the section icons) are embedded in the binary and served by
// the API at a stable public path, so the mail templates' <img src> URLs resolve. Email clients
// load images over HTTPS from a public host (Gmail won't render data: URIs), so these must be
// reachable; shipping them with the API means no separate asset deploy and no broken images.
//
//go:embed assets/*.png
var assetFiles embed.FS

// Assets returns the embedded email PNGs as a filesystem rooted at the image names
// (e.g. "servd-logo.png"), ready to hand to http.FileServer. Point MAIL_ASSET_BASE at the route
// that serves this (e.g. https://api.getservd.io/email).
func Assets() fs.FS {
	sub, err := fs.Sub(assetFiles, "assets")
	if err != nil {
		// assets/ is embedded at build time; this can only fail if the directory was removed.
		panic("mail: embedded assets/ missing: " + err.Error())
	}
	return sub
}
