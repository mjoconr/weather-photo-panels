package web

import _ "embed"

// shortcutAsset is the signed Apple Shortcut offered on the phone upload page and the
// feed admin page. It is generic: when it is added, an import question asks for the
// phone upload link, which the shortcut then posts shared photos to.
//
// The file is built by shortcut/make-shortcut.py and signed on a Mac with
//
//	shortcuts sign --mode anyone --input <unsigned> --output shortcut/send-photos.shortcut
const shortcutAsset = "send-photos.shortcut"

//go:embed shortcut/send-photos.shortcut
var shortcutFile []byte
