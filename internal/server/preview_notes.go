package server

import (
	"bytes"
	"regexp"
)

// previewErrorRecorder keeps a page's last console errors, uncaught errors,
// failed loads and failed requests in window.__anvilNotes, where Anvil's page
// reads them when a note is made in the preview. It only reads; it changes
// nothing about the app.
const previewErrorRecorder = `<script data-anvil-notes>(function(){if(window.__anvilNotes)return;var l=window.__anvilNotes=[];` +
	`function add(t){try{l.push(String(t).slice(0,500));if(l.length>30)l.shift()}catch(e){}}` +
	`function str(a){try{return a instanceof Error?(a.stack||a.message):typeof a==="object"?JSON.stringify(a):String(a)}catch(e){return String(a)}}` +
	`var ce=console.error;console.error=function(){add(Array.prototype.map.call(arguments,str).join(" "));return ce.apply(this,arguments)};` +
	`addEventListener("error",function(e){var t=e.target;if(t&&t!==window&&(t.src||t.href)){add("Failed to load "+(t.src||t.href));return}add((e.message||"Error")+(e.filename?" at "+e.filename+":"+e.lineno:""))},true);` +
	`addEventListener("unhandledrejection",function(e){add("Unhandled rejection: "+str(e.reason))});` +
	`if(window.fetch){var f=window.fetch;window.fetch=function(i,o){var u=typeof i==="string"?i:(i&&i.url)||String(i),m=(o&&o.method)||(i&&i.method)||"GET";` +
	`return f.apply(this,arguments).then(function(r){if(r.status>=400)add(m+" "+u+" -> "+r.status);return r},function(err){add(m+" "+u+" failed: "+err);throw err})}}` +
	`var xo=XMLHttpRequest.prototype.open,xs=XMLHttpRequest.prototype.send;XMLHttpRequest.prototype.open=function(m,u){this.__anvil=m+" "+u;return xo.apply(this,arguments)};` +
	`XMLHttpRequest.prototype.send=function(){var x=this;x.addEventListener("loadend",function(){if(x.status>=400||x.status===0)add(x.__anvil+" -> "+(x.status||"failed"))});return xs.apply(this,arguments)}})();</script>`

// previewNoteButton loads the note button for a preview opened in its own tab
// (web/src/previewNotes.ts). Inside Anvil's preview panel it stays hidden.
const previewNoteButton = `<script type="module" src="/ui/preview-notes.js" data-anvil-notes-button></script>`

var headTag = regexp.MustCompile(`(?i)<head(\s[^>]*)?>`)

// withPreviewErrorRecorder puts the recorder first in a page's head. Pieces
// of HTML without a head, such as fragments an app fetches, stay as they are.
func withPreviewErrorRecorder(body []byte) []byte {
	at := headTag.FindIndex(body)
	if at == nil || bytes.Contains(body, []byte("data-anvil-notes")) {
		return body
	}
	out := make([]byte, 0, len(body)+len(previewErrorRecorder)+len(previewNoteButton))
	out = append(out, body[:at[1]]...)
	out = append(out, previewErrorRecorder...)
	out = append(out, previewNoteButton...)
	return append(out, body[at[1]:]...)
}
