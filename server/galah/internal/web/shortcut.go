package web

import _ "embed"

// shortcutAsset is the signed Apple Shortcut offered on the phone upload page and the
// feed admin page. It is generic and asks nothing when added: the first time it runs
// with photos, it takes the phone upload link from the clipboard (the phone upload page
// copies it when Add Shortcut is tapped) and saves it in galah-upload-link.txt in the
// Shortcuts folder. Run from the Shortcuts app with no photos, it offers to replace the
// saved link with the one on the clipboard. It then posts shared photos to that link.
//
// The file is built by shortcut/make-shortcut.py and signed on a Mac with
//
//	shortcuts sign --mode anyone --input <unsigned> --output shortcut/send-photos.shortcut
const shortcutAsset = "send-photos.shortcut"

//go:embed shortcut/send-photos.shortcut
var shortcutFile []byte
