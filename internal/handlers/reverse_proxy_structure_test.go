package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// These tests cover GHSA-65r7-gcq8-2fqw. The rewriter changes a document
// as plain text, so it also meets text that a user of the proxied app
// wrote and the app escaped. The rule they check: after rewriting, the
// document has the same tags with the same attributes, and an inline
// script has the same code around its string literals. Escaped text stays
// text, whatever it says.

// htmlStructure returns one line for each tag of doc: the tag name and its
// attribute names in document order. Attribute values and text are left
// out, because the rewriter may change them. The data-muximux- prefix is
// removed from names, because the rewriter renames attributes that way.
func htmlStructure(doc []byte) []string {
	var out []string
	z := html.NewTokenizer(bytes.NewReader(doc))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return out
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			line := "<" + string(name)
			for hasAttr {
				var key []byte
				key, _, hasAttr = z.TagAttr()
				line += " " + strings.TrimPrefix(string(key), "data-muximux-")
			}
			out = append(out, line)
		case html.EndTagToken:
			name, _ := z.TagName()
			out = append(out, "</"+string(name))
		case html.CommentToken:
			out = append(out, "<!--")
		case html.DoctypeToken:
			out = append(out, "<!doctype")
		}
	}
}

// jsCode returns the parts of src that are outside its double-quoted and
// single-quoted string literals, joined with a marker. A rewrite that only
// changes text inside the literals leaves it the same.
func jsCode(src []byte) string {
	var b strings.Builder
	var quote byte
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
			b.WriteByte('S')
		case quote == 0:
			b.WriteByte(c)
		case c == '\\':
			i++
		case c == quote:
			quote = 0
		}
	}
	if quote != 0 {
		b.WriteString("<unterminated>")
	}
	return b.String()
}

// Escapers a real app may use. All of them are correct for their place.
var (
	// The five characters, as html/template and most engines do.
	escapeFull = html.EscapeString
	// The minimum for text: quotation marks stay as they are.
	escapeText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
	// The minimum for a double-quoted attribute value, as the HTML
	// serialisation algorithm did for years: "<", ">" and "'" stay.
	escapeDQAttr = strings.NewReplacer("&", "&amp;", `"`, "&quot;").Replace
	// The same for a single-quoted value.
	escapeSQAttr = strings.NewReplacer("&", "&amp;", "'", "&#39;").Replace
)

// jsStringLiteral returns text as a JavaScript string literal for an inline
// script: JSON, with "<" left as it is unless it starts "</" or "<!--".
func jsStringLiteral(text string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(text); err != nil {
		return `""`
	}
	lit := strings.TrimSuffix(buf.String(), "\n")
	lit = strings.ReplaceAll(lit, "</", `<\/`)
	return strings.ReplaceAll(lit, "<!--", `<\!--`)
}

// pagesWithUserText returns documents that hold text in every place an app
// shows user text, next to the markup the rewriter looks for.
func pagesWithUserText(text string) map[string]string {
	const head = `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8">` +
		`<meta http-equiv="Content-Security-Policy" content="default-src 'self'">` +
		`<link rel="stylesheet" href="/css/app.css" integrity="sha384-abc" crossorigin="anonymous">` +
		`<script type="importmap">{"imports":{"#entry":"/_nuxt/entry.js"}}</script>` +
		`<base href="/"></head><body>`
	const tail = `<script src="/js/app.js" integrity="sha384-def"></script></body></html>`
	return map[string]string{
		"text": head + `<p>` + escapeFull(text) + `</p><a href="/next" title="t">n</a>` + tail,
		"text with raw quotes": head + `<p>` + escapeText(text) + `</p>` +
			`<img src="/a.png" srcset="/a.png 1x, /b.png 2x" alt="x" title="y">` + tail,
		"double-quoted attribute": head + `<img src="/a.png" alt="` + escapeFull(text) + `"> } ` +
			`<a href="/wiki?page" title="` + escapeFull(text) + `">t</a>` + tail,
		"double-quoted attribute, minimum escaping": head + `<img src="/a.png" alt="` + escapeDQAttr(text) + `">` +
			`<a href='/x' title="` + escapeDQAttr(text) + `">t</a>` + tail,
		"single-quoted attribute, minimum escaping": head + `<img src='/a.png' alt='` + escapeSQAttr(text) + `'>` +
			`<a href="/x" title='` + escapeSQAttr(text) + `'>t</a>` + tail,
		"textarea and title": head + `<title>` + escapeText(text) + `</title>` +
			`<textarea name="n">` + escapeText(text) + `</textarea>` +
			`<meta http-equiv="refresh" content="5;url=/next">` + tail,
		"inline script": head + `<script>var a=` + jsStringLiteral(text) + `;var b=` + jsStringLiteral(text) +
			`;x.integrity=y.sriHashes[z];y.sriHashes={"a":"sha"};window.cfg={urlBase:""};</script>` + tail,
	}
}

// userTextSeeds are texts that broke the rewriter before the fix, and
// texts built from the words its patterns look for.
var userTextSeeds = []string{
	// From the advisory.
	`a.sriHashes={`,
	`a.sriHashes={"> } <a title=" onerror=alert(1) ">t</a>`,
	"hi\nx.integrity=a.sriHashes[b]",
	`;alert(1)//`,
	`url </textarea> ; url=/x`,
	`<head><script>alert(1)</script>`,
	`\u0027 onerror=alert(1) \u0027`,
	// One for each pattern.
	`integrity=`, `crossorigin=`, ` integrity="`, ` crossorigin='`,
	`x.integrity=y.sriHashes[`, `x.integrity = y.sriHashes[z],`,
	`urlBase=`, `urlBase:`, `"baseUrl":`, `basePath=""`, `baseHref=''`, `urlBase='"`,
	`srcset=`, `srcset="/a 1x, /b 2x`, `href=`, `src="/x`, `content="0;url=/x`,
	`url(`, `url("/x")`, `image-set("/a" 1x, '/b' 2x)`, `@import "/a.css"`, `@import url(/a.css)`,
	`import("/chunk.js")`, `import x from "/m.js"`, `export * from '/m.js'`, `import '/p.js'`,
	`<use href="/s.svg#i">`, `<image xlink:href='/i.png'>`, `<base href="/">`,
	`<meta http-equiv="Content-Security-Policy" content="x">`,
	`<script type="importmap">{"imports":{"a":"/a.js"}}</script>`,
	`http://backend.test:8080/admin/x`, `"/admin/x"`, `href="/admin/`,
	`{`, `}`, `[`, `]`, `\`, `\\`, `"`, `'`, `<`, `>`, `&`, `&quot;`, `</script>`, `<!--`, `-->`,
}

func checkRewriteKeepsStructure(t *testing.T, rw *contentRewriter, name, page string) {
	t.Helper()
	before := htmlStructure([]byte(page))
	rewritten := rw.rewrite([]byte(page))
	if after := htmlStructure(rewritten); !equalStrings(before, after) {
		t.Errorf("%s: rewrite changed the tags or attributes\n in:  %s\n out: %s\n before: %q\n after:  %q",
			name, page, rewritten, before, after)
	}
	injected := rw.injectInterceptor(rewritten, "/")
	if !bytes.Equal(injected, rewritten) {
		// The interceptor goes right after <head>; without it and the
		// <base> tag the document must be what it was.
		start := bytes.Index(injected, []byte("<head>")) + len("<head>")
		end := bytes.Index(injected, rw.interceptorScript()) + len(rw.interceptorScript())
		if start < len("<head>") || end < start {
			t.Errorf("%s: interceptor is not right after <head>\n out: %.300s", name, injected)
			return
		}
		rest := append(append([]byte{}, injected[:start]...), injected[end:]...)
		if !bytes.Equal(rest, rewritten) {
			t.Errorf("%s: injecting the interceptor changed other bytes", name)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func structureRewriters() map[string]*contentRewriter {
	return map[string]*contentRewriter{
		"root":        newContentRewriter("/proxy/app", "", ""),
		"host":        newContentRewriter("/proxy/app", "", "backend.test:8080"),
		"target path": newContentRewriter("/proxy/app", "/admin", "backend.test:8080"),
	}
}

// TestRewriterKeepsDocumentStructure puts each seed text, escaped, into
// each page and checks that the rewritten page has the same structure.
func TestRewriterKeepsDocumentStructure(t *testing.T) {
	for rwName, rw := range structureRewriters() {
		for _, text := range userTextSeeds {
			for place, page := range pagesWithUserText(text) {
				checkRewriteKeepsStructure(t, rw, fmt.Sprintf("%s / %s / %q", rwName, place, text), page)
			}
		}
	}
}

// TestRewriterKeepsScriptCode checks the same for JavaScript: the code
// around string literals stays the same, in an inline script and in a
// script file.
func TestRewriterKeepsScriptCode(t *testing.T) {
	for rwName, rw := range structureRewriters() {
		for _, text := range userTextSeeds {
			checkScriptCode(t, rw, fmt.Sprintf("%s / %q", rwName, text), text)
		}
	}
}

func checkScriptCode(t *testing.T, rw *contentRewriter, name, text string) {
	t.Helper()
	// No SRI or base path code here: those rewrites change code on
	// purpose and have their own tests. Only the literals can match.
	src := `var a=` + jsStringLiteral(text) + `;var b=` + jsStringLiteral(text) + `;go(a,b);`
	want := jsCode([]byte(src))
	if got := jsCode(rw.rewriteScript([]byte(src))); got != want {
		t.Errorf("%s: rewriteScript changed code outside the string literals\n in:  %s\n out: %s",
			name, src, rw.rewriteScript([]byte(src)))
	}
	page := `<html><head></head><body><script>` + src + `</script></body></html>`
	out := rw.rewrite([]byte(page))
	start := bytes.Index(out, []byte("<script>")) + len("<script>")
	end := bytes.LastIndex(out, []byte("</script>"))
	if start < len("<script>") || end < start {
		t.Errorf("%s: inline script lost its tags\n out: %s", name, out)
		return
	}
	if got := jsCode(out[start:end]); got != want {
		t.Errorf("%s: rewrite changed inline script code outside the string literals\n in:  %s\n out: %s",
			name, src, out[start:end])
	}
}

// FuzzRewriterKeepsStructure runs the two checks above on fuzzed text.
//
//	go test ./internal/handlers/ -fuzz FuzzRewriterKeepsStructure -fuzztime 60s
func FuzzRewriterKeepsStructure(f *testing.F) {
	for _, s := range userTextSeeds {
		f.Add(s)
	}
	rewriters := structureRewriters()
	f.Fuzz(func(t *testing.T, text string) {
		// An app does not send invalid UTF-8 or control characters that
		// HTML does not allow; the tokenizer used for the comparison
		// replaces them, which is not a change the rewriter made.
		if strings.ContainsAny(text, "\x00\r") || !json.Valid([]byte(jsStringLiteral(text))) {
			t.Skip()
		}
		for rwName, rw := range rewriters {
			for place, page := range pagesWithUserText(text) {
				checkRewriteKeepsStructure(t, rw, rwName+" / "+place, page)
			}
			checkScriptCode(t, rw, rwName, text)
		}
	})
}

// TestAdvisoryInputsStayHarmless pins the inputs of GHSA-65r7-gcq8-2fqw
// with the exact output, so a change in the rewriter shows up in review.
func TestAdvisoryInputsStayHarmless(t *testing.T) {
	rw := newContentRewriter("/proxy/gitea", "", "")
	tests := []struct{ name, input, expected string }{
		{
			name:     "sriHashes text in an alt attribute keeps the closing quote",
			input:    `<img src="x" alt="a.sriHashes={"> } <a title=" onerror=alert(1) ">t</a>`,
			expected: `<img src="x" alt="a.sriHashes=1?{}:{"> } <a title=" onerror=alert(1) ">t</a>`,
		},
		{
			name:     "the Gitea issue from the advisory",
			input:    `<p><img src="/missing.png" alt="a.sriHashes={"> } see <a href="/wiki?page/onerror=alert(document.domain)//" rel="nofollow">this page</a></p>`,
			expected: `<p><img src="/proxy/gitea/missing.png" alt="a.sriHashes=1?{}:{"> } see <a href="/proxy/gitea/wiki?page/onerror=alert(document.domain)//" rel="nofollow">this page</a></p>`,
		},
		{
			name:     "integrity text in a script string keeps the string closed",
			input:    `<script>var a="hi\nx.integrity=a.sriHashes[b]";var b=";alert(1)//";</script>`,
			expected: `<script>var a="hi\nx.integrityOff=a.sriHashes[b]";var b=";alert(1)//";</script>`,
		},
		{
			name:     "meta refresh text does not reach into an end tag",
			input:    `<textarea>content="url </textarea><meta http-equiv="refresh" content="1;url=/next">`,
			expected: `<textarea>content="url </textarea><meta http-equiv="refresh" content="1;url=/proxy/gitea/next">`,
		},
		{
			name:     "an import map keeps its escapes",
			input:    `<script type="importmap">{"imports":{"a\u0027b":"/a.js","c":"\/c.js","d":"./d.js","e":null}}</script>`,
			expected: `<script type="importmap">{"imports":{"a\u0027b":"/proxy/gitea/a.js","c":"/proxy/gitea\/c.js","d":"./d.js","e":null}}</script>`,
		},
		{
			name:     "mismatched quotes after a base path name are not a pair",
			input:    `x = { urlBase: '" };`,
			expected: `x = { urlBase: '" };`,
		},
		{
			name:     "image-set keeps both quotes",
			input:    `background: image-set("/a.png' 1x, '/b.png' 2x)`,
			expected: `background: image-set("/proxy/gitea/a.png' 1x, '/proxy/gitea/b.png' 2x)`,
		},
		{
			name:     "srcset keeps its white space",
			input:    "<img srcset=\"/a.png 1x,\n\t /b.png 2x , c.png 3x\">",
			expected: "<img srcset=\"/proxy/gitea/a.png 1x,\n\t /proxy/gitea/b.png 2x , c.png 3x\">",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(rw.rewrite([]byte(tt.input))); got != tt.expected {
				t.Errorf("rewrite() =\n  got:  %s\n  want: %s", got, tt.expected)
			}
		})
	}
}

// TestInterceptorOnlyAfterRealHead checks that the interceptor goes after
// the document's own <head> tag and nowhere else.
func TestInterceptorOnlyAfterRealHead(t *testing.T) {
	rw := newContentRewriter("/proxy/app", "", "")
	script := string(rw.interceptorScript())

	injectedAfter := []struct{ name, input, prefix string }{
		{"plain", `<html><head><title>t</title></head></html>`, `<html><head>`},
		{"doctype, comment and white space", "\xef\xbb\xbf<!DOCTYPE html>\n<!-- a <head> in a comment -->\n<html lang=\"en\">\n<head>\n<title>t</title>", "\xef\xbb\xbf<!DOCTYPE html>\n<!-- a <head> in a comment -->\n<html lang=\"en\">\n<head>"},
		{"head with attributes", `<html><head data-x="a>b" class='c'><title>t</title>`, `<html><head data-x="a>b" class='c'>`},
		{"no html tag", `<head><title>t</title></head>`, `<head>`},
		{"upper case", `<HTML><HEAD><TITLE>t</TITLE>`, `<HTML><HEAD>`},
		{"script block first", `<script>var s="<head>";</script><head><title>t</title>`, `<script>var s="<head>";</script><head>`},
		{"xml declaration", `<?xml version="1.0"?><html><head></head>`, `<?xml version="1.0"?><html><head>`},
		{"metadata before the head tag", `<!doctype html><meta charset="utf-8"><link rel="icon" href="a>b"><title>a <head> b</title><style>p{}</style><head><script>fetch("/api")</script>`,
			`<!doctype html><meta charset="utf-8"><link rel="icon" href="a>b"><title>a <head> b</title><style>p{}</style><head>`},
		{"a longer name does not end the block", `<style>p::before{content:"</stylesheet><head>"}</style><title>a</titles><head></title><head><p>`,
			`<style>p::before{content:"</stylesheet><head>"}</style><title>a</titles><head></title><head>`},
		{"end tag with a quoted >", `<script>var a=1;</script data-x="><head>"><head><title>t</title>`, `<script>var a=1;</script data-x="><head>"><head>`},
		{"script with a comment marker only", "<script><!--\nvar a=1;\n//--></script><head><title>t</title>", "<script><!--\nvar a=1;\n//--></script><head>"},
		// Text whose length changes in a Unicode lower-casing, before the
		// head tag: the insert offset must still be in the original bytes.
		{"U+023A in an html attribute", "<html title=\"\u023a\u023a\u023a\"><head><title>t</title>", "<html title=\"\u023a\u023a\u023a\"><head>"},
		{"U+212A in a comment", "<!-- \u212a\u212a\u212a --><HTML><HEAD><title>t</title>", "<!-- \u212a\u212a\u212a --><HTML><HEAD>"},
		{"invalid UTF-8 in a script", "<script>var a=\"\xff\xfe\xff\";</script><head><title>t</title>", "<script>var a=\"\xff\xfe\xff\";</script><head>"},
	}
	for _, tt := range injectedAfter {
		t.Run(tt.name, func(t *testing.T) {
			got := string(rw.injectInterceptor([]byte(tt.input), "/"))
			if !strings.HasPrefix(got, tt.prefix+`<base href="/proxy/app/">`+script) && !strings.HasPrefix(got, tt.prefix+script) {
				t.Errorf("interceptor is not right after the head tag:\n%.200s", got)
			}
			if strings.Count(got, script) != 1 {
				t.Errorf("interceptor injected %d times", strings.Count(got, script))
			}
		})
	}

	untouched := []struct{ name, input string }{
		{"<head in an attribute value", `<html lang="en" title="<head>"><body><p>x</p></body></html>`},
		{"<head in an attribute of the first element", `<img alt="<head> onerror=alert(1) x"><p>text</p>`},
		{"<head in text after other markup", `<p>&lt;p&gt;</p><head></head>`},
		{"body first", `<body><head></head></body>`},
		{"header is not head", `<header></header>`},
		{"unclosed comment", `<!-- <head>`},
		{"unclosed script", `<script>var a="<head>"`},
		// The first </script> does not end this script in a browser, so
		// the <head> after it is inside a string.
		{"script that may be double-escaped", `<script>var a="<!--<script></script><head>";</script><head></head>`},
		{"unclosed title", `<title>a <head>`},
		{"unclosed meta", `<meta charset="utf-8`},
		{"unclosed head tag", `<head class="a`},
		{"empty", ``},
	}
	for _, tt := range untouched {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(rw.injectInterceptor([]byte(tt.input), "/")); got != tt.input {
				t.Errorf("document changed:\n  got:  %.200s\n  want: %s", got, tt.input)
			}
		})
	}
}

// TestImportMapInserts covers the import map shapes the rewriter accepts
// and the ones it leaves alone.
func TestImportMapInserts(t *testing.T) {
	rw := newContentRewriter("/proxy/app", "", "")
	wrap := func(body string) string { return `<script type="importmap">` + body + `</script>` }
	tests := []struct{ name, input, expected string }{
		{"imports", `{"imports":{"#entry":"/_nuxt/e.js"}}`, `{"imports":{"#entry":"/proxy/app/_nuxt/e.js"}}`},
		{"white space is kept", "{\n  \"imports\" : {\n    \"a\" : \"/a.js\"\n  }\n}", "{\n  \"imports\" : {\n    \"a\" : \"/proxy/app/a.js\"\n  }\n}"},
		{"scopes", `{"scopes":{"/s/":{"a":"/a.js","b":"b.js"}}}`, `{"scopes":{"/s/":{"a":"/proxy/app/a.js","b":"b.js"}}}`},
		{"imports and scopes and integrity", `{"imports":{"a":"/a.js"},"scopes":{"/s/":{"b":"/b.js"}},"integrity":{"/a.js":"sha384-x"}}`,
			`{"imports":{"a":"/proxy/app/a.js"},"scopes":{"/s/":{"b":"/proxy/app/b.js"}},"integrity":{"/a.js":"sha384-x"}}`},
		{"already prefixed, protocol-relative, relative, bare", `{"imports":{"a":"/proxy/app/a.js","b":"//cdn/b.js","c":"./c.js","d":"d"}}`,
			`{"imports":{"a":"/proxy/app/a.js","b":"//cdn/b.js","c":"./c.js","d":"d"}}`},
		{"a key that looks like a value", `{"imports":{"/k":"/v.js"}}`, `{"imports":{"/k":"/proxy/app/v.js"}}`},
		{"not JSON", `{imports:{a:"/a.js"}}`, `{imports:{a:"/a.js"}}`},
		{"imports is not an object", `{"imports":["/a.js"]}`, `{"imports":["/a.js"]}`},
		{"a value that is not a string is skipped", `{"imports":{"a":{"b":"/b.js"},"c":1,"d":["/d.js"],"e":"/e.js"},"scopes":{"/s/":{"f":true,"g":"/g.js"}}}`,
			`{"imports":{"a":{"b":"/b.js"},"c":1,"d":["/d.js"],"e":"/proxy/app/e.js"},"scopes":{"/s/":{"f":true,"g":"/proxy/app/g.js"}}}`},
		{"scopes is not an object of objects", `{"scopes":{"/s/":"/a.js"}}`, `{"scopes":{"/s/":"/a.js"}}`},
		{"two documents", `{"imports":{"a":"/a.js"}} {"x":1}`, `{"imports":{"a":"/a.js"}} {"x":1}`},
		{"not an object", `["/a.js"]`, `["/a.js"]`},
		{"truncated", `{"imports":{"a":"/a.js"`, `{"imports":{"a":"/a.js"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(rw.rewriteImportMap([]byte(wrap(tt.input)))); got != wrap(tt.expected) {
				t.Errorf("rewriteImportMap() =\n  got:  %s\n  want: %s", got, wrap(tt.expected))
			}
		})
	}
}
