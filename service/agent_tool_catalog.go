package service

import (
	harnessv1 "vantaloom.dev/proto/gen/vantaloom/harness/v1"
)

// The agent's browser tools as declared to the harness (spec docs/research/v3-roadmap-2026-12/L19-agent-browser-should.md).
// Each description says only how to use that tool; the ref rules live in inspect and act.

const agentToolsOwner = "builtin.browser-sessions"

const (
	schemaPageID  = `"page_id":{"type":"string","description":"One of your page ids (vantaloom_browser_pages); default: the page you used last."}`
	schemaPurpose = `"purpose":{"type":"string","description":"What this step is for, in the user's language, at most 20 characters (e.g. 打开文档 / 填写邮箱 / Open the docs). Shown to the user in the conversation. Optional."}` +
		`,"machine":{"type":"string","description":"Optional authorized remote machine ID to execute browser action on (omit for this session's machine)."}`
)

func agentToolDescriptors() []*harnessv1.CapabilityToolDescriptor {
	tool := func(name, title, desc, schema string, risk harnessv1.CapabilityRiskLevel, readOnly, parallel bool) *harnessv1.CapabilityToolDescriptor {
		return &harnessv1.CapabilityToolDescriptor{
			Name:            name,
			Title:           title,
			Description:     desc,
			InputSchemaJson: schema,
			RiskLevel:       risk,
			ReadOnly:        readOnly,
			ParallelSafe:    parallel,
			OwnerPluginId:   agentToolsOwner,
			// No agent has a browser of its own (G5): every agent in every mode is offered these, the direct and
			// official-subscription mounts included.
			CrossAgent: true,
		}
	}
	const (
		readOnly = harnessv1.CapabilityRiskLevel_CAPABILITY_RISK_LEVEL_READ_ONLY
		write    = harnessv1.CapabilityRiskLevel_CAPABILITY_RISK_LEVEL_WORKSPACE_WRITE
		network  = harnessv1.CapabilityRiskLevel_CAPABILITY_RISK_LEVEL_EXTERNAL_NETWORK
	)
	return []*harnessv1.CapabilityToolDescriptor{
		tool("vantaloom_browser_open", "Open Browser Page",
			"Open a web page in a new browser tab that you control. The user watches it live in their workbench and can take over or take it back. Give `url` (scheme optional) or `query` (searched with the user's default search engine). Pages use this conversation's own browsing data (cookies persist across turns; localStorage does not), not the user's logins: ask with vantaloom_browser_request_login when a task needs one. Returns the page id and a compact accessibility tree (see vantaloom_browser_inspect for the format).",
			`{"type":"object","properties":{"url":{"type":"string","description":"Web address (http/https; scheme optional)."},"query":{"type":"string","description":"Words to search for instead of a URL."},`+schemaPurpose+`}}`,
			network, false, false),
		tool("vantaloom_browser_navigate", "Navigate Browser Page",
			"Go to `url` in one of your pages, or `action` back / forward / reload (reload also recovers a crashed page). A new document expires the page's earlier refs. Returns the page and a compact accessibility tree.",
			`{"type":"object","properties":{`+schemaPageID+`,"url":{"type":"string"},"action":{"type":"string","enum":["back","forward","reload"]},`+schemaPurpose+`}}`,
			network, false, false),
		tool("vantaloom_browser_inspect", "Inspect Browser Page",
			"Read one of your pages as its accessibility tree: one line per node, `@e12 role \"name\" = \"value\" -> url [states]`, indentation = nesting; `text \"…\"` lines are plain text. Refs like @e12 name elements for vantaloom_browser_act. They stay valid while the page's document is unchanged (repeated or parallel queries never expire each other's refs) and expire when the document changes (navigation, reload): then query again. Prefer this over screenshots to find controls and read text. "+
				"Filters turn it into a query: `role` (exact, e.g. button, link, textbox, combobox, checkbox, heading, row, dialog), `name` (the element's own accessible name, exact), `text` (substring of name or value; combined with role or name it matches anywhere in the node's subtree, so role=row text=ORD-1113 returns that row with its controls), `state` (e.g. disabled=true, checked=false). A query lists each match with its subtree and ends with `matches: N` (an exact count even when the listing is cut). Long runs of same-role siblings are elided past the first few with a count; query to reach them. "+
				"`diff: true` lists only nodes added (+), removed (-) or changed (~) since your last inspect or diff of this document (the first one returns the full tree and sets the baseline): after an action whose result doesn't confirm its effect, diff instead of inspecting everything again. A full inspect ends by saying whether a screenshot could add anything. Refused while a JavaScript dialog is open.",
			`{"type":"object","properties":{`+schemaPageID+`,"role":{"type":"string"},"name":{"type":"string"},"text":{"type":"string"},"state":{"type":"string"},"diff":{"type":"boolean"},"max_nodes":{"type":"integer","minimum":1,"maximum":2000,"description":"Maximum nodes to list (default 400; queries 200). Keep it small and query narrowly."},`+schemaPurpose+`}}`,
			readOnly, true, true),
		tool("vantaloom_browser_act", "Act On Browser Elements",
			"Operate on elements of one page by ref (from vantaloom_browser_inspect). Operations: press (scrolls it into view, then a real mouse click at its center; refused if something covers it), focus, set_text (replaces the field's whole text with `text`; empty clears; reads the value back), press_key (focuses the ref, then presses `text`: Enter, Tab, Escape, ArrowDown, ctrl+a or one character), select (native <select>: the option whose label or value is `text`), hover, scroll (`text` up/down/left/right: one step of a scrollable container, else scrolls the element into view). The user sees the cursor move and click in their tab. "+
				"`steps` (at most 8, each {reference, operation, text}) runs several operations in order on refs from the same observation, e.g. fill a form and press Save. It stops at the first failure or when the document changes; the remaining steps are reported as skipped (after a failure their refs still work; after a document change query again). Use steps instead of separate calls when the plan is known; don't combine with reference/operation. "+
				"Each step reports what it caused: navigation, new pages (yours too), downloads, dialogs, live-region text such as toasts (read it from the result; it is gone seconds later). If the user has taken over the page, the call waits for the hand-back (up to 45 s).",
			`{"type":"object","properties":{"reference":{"type":"string","description":"A ref such as @e12."},"operation":{"type":"string","enum":["press","focus","set_text","press_key","select","hover","scroll"]},"text":{"type":"string"},"steps":{"type":"array","minItems":1,"maxItems":8,"items":{"type":"object","properties":{"reference":{"type":"string"},"operation":{"type":"string","enum":["press","focus","set_text","press_key","select","hover","scroll"]},"text":{"type":"string"}},"required":["reference","operation"],"additionalProperties":false}},`+schemaPurpose+`}}`,
			write, false, false),
		tool("vantaloom_browser_input", "Browser Pointer And Keyboard",
			"Pointer and keyboard at viewport coordinates, for what refs can't reach (canvas, maps, drag and drop, custom widgets). Coordinates are viewport CSS pixels, the pixels of vantaloom_browser_screenshot; the viewport follows the user's tab size, so use a fresh screenshot. Actions run in order: click / double_click / right_click / move (`coordinate` [x, y]; optional `modifiers` such as ctrl or shift+ctrl), drag (from `coordinate` to `to`), type (`text` into the focused element), key (`text`: Enter, ctrl+a, …), scroll (`scroll_direction`, `scroll_amount` notches, at `coordinate` or the center), wait (`duration_ms`, at most 5000). Clicks report the element that was hit. `screenshot: true` adds a screenshot after the last action. When the element is in the tree, use vantaloom_browser_act instead.",
			`{"type":"object","properties":{`+schemaPageID+`,"actions":{"type":"array","minItems":1,"maxItems":16,"items":{"type":"object","properties":{"action":{"type":"string","enum":["click","double_click","right_click","move","drag","type","key","scroll","wait"]},"coordinate":{"type":"array","items":{"type":"number"},"minItems":2,"maxItems":2},"to":{"type":"array","items":{"type":"number"},"minItems":2,"maxItems":2},"text":{"type":"string"},"modifiers":{"type":"string"},"scroll_direction":{"type":"string","enum":["up","down","left","right"]},"scroll_amount":{"type":"integer","minimum":1,"maximum":30},"duration_ms":{"type":"integer","minimum":1,"maximum":5000}},"required":["action"],"additionalProperties":false}},"screenshot":{"type":"boolean"},`+schemaPurpose+`},"required":["actions"]}`,
			write, false, false),
		tool("vantaloom_browser_screenshot", "Browser Screenshot",
			"Screenshot of one of your pages' viewport. Image pixels = viewport CSS pixels = the coordinates of vantaloom_browser_input. `region` [x1, y1, x2, y2] returns that part at 2x for small details. Use it for what the tree can't tell (layout, images, canvas, visual state); read text and find controls with vantaloom_browser_inspect.",
			`{"type":"object","properties":{`+schemaPageID+`,"region":{"type":"array","items":{"type":"number"},"minItems":4,"maxItems":4},`+schemaPurpose+`}}`,
			readOnly, true, true),
		tool("vantaloom_browser_wait", "Wait For Browser Page",
			"Wait until something holds on one of your pages and return as soon as it does (checked every 0.25 s up to `timeout_ms`, default 10000, at most 30000): `text` appears, `text_gone` disappears, the URL contains `url_contains`, the page `loaded`, or the user `handed_back` a page they took over. Returns early when a dialog opens or the page crashes or is taken back. Without a condition it waits `timeout_ms`. Not for long jobs: end your turn instead.",
			`{"type":"object","properties":{`+schemaPageID+`,"text":{"type":"string"},"text_gone":{"type":"string"},"url_contains":{"type":"string"},"loaded":{"type":"boolean"},"handed_back":{"type":"boolean"},"timeout_ms":{"type":"integer","minimum":100,"maximum":30000},`+schemaPurpose+`}}`,
			readOnly, true, false),
		tool("vantaloom_browser_dialog", "Answer Browser Dialog",
			"Answer the JavaScript alert / confirm / prompt / beforeunload dialog open on one of your pages (while it is open the page is frozen and other browser calls are refused). `accept` true = OK / leave, false = Cancel / stay; `text` is the answer to a prompt.",
			`{"type":"object","properties":{`+schemaPageID+`,"accept":{"type":"boolean"},"text":{"type":"string"},`+schemaPurpose+`},"required":["accept"]}`,
			write, false, false),
		tool("vantaloom_browser_pages", "List Browser Pages",
			"List your browser pages in this conversation (id, title, URL, who controls it, loading or crashed, anything waiting for the user), the pages the user opened in it (you may use one only after the user agrees: your first call naming it asks them), and this conversation's recent downloads with their file paths. The page you used last is the default when page_id is omitted.",
			`{"type":"object","properties":{`+schemaPurpose+`}}`,
			readOnly, true, true),
		tool("vantaloom_browser_close", "Close Browser Page",
			"Close one of your pages (its tab closes too). `keep_open: true` leaves it open for the user instead: it becomes theirs and you can't use it any more.",
			`{"type":"object","properties":{"page_id":{"type":"string"},"keep_open":{"type":"boolean"},`+schemaPurpose+`},"required":["page_id"]}`,
			write, false, false),
		tool("vantaloom_browser_request_login", "Request Website Login",
			"Ask the user to share their login for a website (e.g. github.com) with your browsing data, with a one-sentence `reason` they will read. The user answers an approval request; the call waits for the answer. If they agree, your pages on that site use their login (reload a page already open on it). You never see cookies or passwords. Ask only when the task needs the user's account, and only once.",
			`{"type":"object","properties":{"site":{"type":"string"},"reason":{"type":"string"},`+schemaPurpose+`},"required":["site","reason"]}`,
			write, false, false),
		tool("vantaloom_browser_console", "Browser Console",
			"Recent console messages and uncaught exceptions of one of your pages (up to 100, oldest first), e.g. to debug a web app you are building; `clear: true` empties the buffer after reading. With `expression`, runs that JavaScript in the page like the DevTools console (top-level await works) and returns its value as JSON (or the exception) and what it logged meanwhile — for reading state the accessibility tree does not show, or doing what no ref can. Waits like act while the user drives the page.",
			`{"type":"object","properties":{`+schemaPageID+`,"clear":{"type":"boolean"},"expression":{"type":"string","description":"JavaScript to run in the page; omit to only read the console."},`+schemaPurpose+`}}`,
			write, false, false),
	}
}
