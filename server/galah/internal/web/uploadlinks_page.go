package web

import (
	"html/template"
	"net/http"
)

// phoneUnknown answers any other /u/... address exactly like an unknown token.
func (s *Server) phoneUnknown(w http.ResponseWriter, r *http.Request) {
	linkHeaders(w)
	s.linkNotFound(w, r, wantsLinkJSON(r))
}

const phoneStyle = `<link rel="stylesheet" href="/u/assets/phone.css">`

var phoneTpl = template.Must(template.New("phone").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="robots" content="noindex, nofollow">
<meta name="referrer" content="no-referrer">
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="mobile-web-app-capable" content="yes">
<meta name="apple-mobile-web-app-status-bar-style" content="default">
<meta name="apple-mobile-web-app-title" content="Add photos">
<meta name="theme-color" content="#2f6b45">
<link rel="apple-touch-icon" href="/u/assets/icon-180.png">
<link rel="icon" href="/u/assets/icon.svg" type="image/svg+xml">
<link rel="icon" href="/u/assets/favicon.ico" sizes="32x32">
<link rel="manifest" href="{{.Manifest}}">
<title>Add photos to {{.FeedName}}</title>
` + phoneStyle + `
</head>
<body>
<main class="wrap">
<header class="head">
<p class="kicker">Add photos to</p>
<h1>&ldquo;{{.FeedName}}&rdquo;</h1>
</header>

{{if .Msg}}<div class="msg {{if .MsgBad}}bad{{else}}good{{end}}" id="flash" role="status">{{.Msg}}</div>{{end}}

<form method="post" action="{{.Action}}" enctype="multipart/form-data" id="phone-form" data-feed="{{.FeedName}}" data-sender="{{.DefaultSender}}">
<div class="pick">
<input type="file" id="photo-input" name="photo" accept="image/*,.heic,.heif" multiple class="file-input">
<label for="photo-input" class="big-btn choose" id="choose-btn"><span class="ico" aria-hidden="true">&#128247;</span> Choose photos</label>
<p class="hint">Opens your Photos. You can scroll back years and pick several at once.</p>
</div>

<section class="queue-box" id="queue-box" hidden aria-live="polite">
<h2 id="queue-count"></h2>
<ul class="queue" id="queue"></ul>
</section>

<div class="details">
<label class="field"><span>Your name <small>(shown under the photo)</small></span>
<input type="text" name="sender" id="sender" maxlength="80" value="{{.DefaultSender}}" autocomplete="name" placeholder="optional"></label>
<label class="field"><span>Caption <small>(optional)</small></span>
<input type="text" name="caption" id="caption" maxlength="300" placeholder="optional"></label>
</div>

<button type="submit" class="big-btn add" id="add-btn">Add photos to &ldquo;{{.FeedName}}&rdquo;</button>
</form>

<section class="done" id="done" hidden aria-live="polite">
<p class="done-tick" aria-hidden="true">&#10003;</p>
<h2 id="done-text"></h2>
<p class="done-note" id="done-note"></p>
<button type="button" class="big-btn choose" id="more-btn">Add more photos</button>
</section>

<section class="setup" id="shortcut-setup" aria-labelledby="shortcut-h">
<h2 id="shortcut-h">Send straight from Photos</h2>
<p class="setup-text">Add the <strong>Send Photos</strong> shortcut. Then, in Photos, pick photos, tap <strong>Share</strong> and choose <strong>Send Photos</strong>.</p>
<ol class="steps">
<li>Tap <strong>Add Shortcut</strong>. This page copies your upload link for the shortcut.</li>
<li>Open the shortcut if it does not open by itself, then tap <strong>Add Shortcut</strong> in the Shortcuts app. Done.</li>
<li>In <strong>Photos</strong>, pick photos, tap <strong>Share</strong> and choose <strong>Send Photos</strong>. The first time, it picks up the copied link and remembers it. If the iPhone asks to paste, tap <strong>Allow Paste</strong>.</li>
</ol>
<div class="btn-row">
<button type="button" class="mid-btn copy" id="copy-link">Copy link</button>
<a class="mid-btn shortcut" id="add-shortcut" href="/u/assets/send-photos.shortcut">Add Shortcut</a>
</div>
<p class="copy-status" id="copy-status" role="status" aria-live="polite"></p>
<p class="link-text" id="page-link">{{.LinkURL}}</p>
</section>

<section class="setup" id="homescreen-setup" aria-labelledby="homescreen-h">
<h2 id="homescreen-h">Add to Home Screen</h2>
<p class="setup-text">In <strong>Safari</strong> on the iPhone, tap <strong>&bull;&bull;&bull;</strong>, then <strong>Share</strong>, then <strong>View More</strong> (scroll down if you do not see it), then <strong>Add to Home Screen</strong>, then <strong>Add</strong>.</p>
</section>
</main>
<script src="/u/assets/phone.js" defer></script>
</body>
</html>
`))

var phoneNotFoundTpl = template.Must(template.New("nf").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow"><meta name="referrer" content="no-referrer">
<link rel="icon" href="/u/assets/icon.svg" type="image/svg+xml">
<title>Link not found</title>` + phoneStyle + `</head>
<body><main class="wrap"><header class="head"><h1>This link does not work</h1></header>
<p class="hint">Please ask for a new upload link.</p></main></body></html>
`))

var phoneBusyTpl = template.Must(template.New("busy").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow"><meta name="referrer" content="no-referrer">
<link rel="icon" href="/u/assets/icon.svg" type="image/svg+xml">
<title>Please wait</title>` + phoneStyle + `</head>
<body><main class="wrap"><header class="head"><h1>Please wait a moment</h1></header>
<p class="hint">{{.}}</p></main></body></html>
`))
