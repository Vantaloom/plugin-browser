package service

import (
	"strings"
	"testing"
)

// H4: vantaloom_browser_console with `expression` runs JavaScript in the agent's page: the value comes back as JSON,
// top-level await works, what it logged is reported, an exception is an error result; without `expression` the
// tool only reads the console as before.
func TestAgentBrowserEvalLive(t *testing.T) {
	x := startAgentToolsHarness(t, t.TempDir())
	const conv = "conv-eval"
	opened := x.ok(conv, "vantaloom_browser_open", map[string]any{"url": x.site.URL + "/form"})
	pageID := pageIDIn(t, opened)

	title := x.ok(conv, "vantaloom_browser_console", map[string]any{"page_id": pageID, "expression": "document.querySelectorAll('input').length > 0 ? {title: document.title, ok: true} : null"})
	mustContain(t, title, `"ok":true`)

	awaited := x.ok(conv, "vantaloom_browser_console", map[string]any{"page_id": pageID, "expression": "console.log('from-eval'); await new Promise(r => setTimeout(() => r(42), 30))"})
	mustContain(t, awaited, "42", "Console during the call:", "from-eval")

	thrown := x.call(conv, "vantaloom_browser_console", map[string]any{"page_id": pageID, "expression": "throw new Error('boom-eval')"})
	if !thrown.GetIsError() || !strings.Contains(thrown.GetContentText(), "boom-eval") {
		t.Fatalf("an exception is an error result: %v %s", thrown.GetIsError(), thrown.GetContentText())
	}

	undef := x.ok(conv, "vantaloom_browser_console", map[string]any{"page_id": pageID, "expression": "void 0"})
	mustContain(t, undef, "undefined")

	read := x.ok(conv, "vantaloom_browser_console", map[string]any{"page_id": pageID})
	mustContain(t, read, "from-eval")
}
