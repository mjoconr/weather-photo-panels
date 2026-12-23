package web

import "net/http"

// The galah site icon: a front-facing galah (pink face and chest, pale swept crest,
// grey wings and body) on the admin green. One drawing, static/icon.svg, is the
// source; the PNG and ICO files beside it are rendered from it and embedded so the
// binary stays self-contained.
//
// It is served from three places so every page can load it from a path that reaches it:
//
//	GET /admin/static/{icon.svg,icon-32.png,icon-180.png,icon-512.png,favicon.ico}  admin pages (LAN/VPN)
//	GET /u/assets/{icon.svg,icon-32.png,icon-180.png,icon-512.png,favicon.ico}      public phone upload pages
//	GET /favicon.ico                                                                 browsers asking at the site root

// iconFile returns the content type and bytes of an embedded icon file.
func iconFile(name string) (string, []byte) {
	b, err := staticFS.ReadFile("static/" + name)
	if err != nil {
		return "", nil
	}
	switch name {
	case "icon.svg":
		return "image/svg+xml", b
	case "favicon.ico":
		return "image/x-icon", b
	default:
		return "image/png", b
	}
}

// favicon answers /favicon.ico for browsers that ask for it at the site root.
func (s *Server) favicon(w http.ResponseWriter, r *http.Request) {
	ctype, b := iconFile("favicon.ico")
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}
