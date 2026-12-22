# Browser

Web pages in tabs of the workbench, on a real Chromium, and the browser tools of agents on the same pages.

| Directory | |
| --- | --- |
| `service/` | Pages, picture stream, input, and the tools of agents. |
| `locator/`, `cdp/` | Finding or downloading a Chromium, and the protocol to it. |
| `ui/sessions` | The interface service `browserSessions`. |
| `ui/tab` | The browser tab and its settings page. |

- The live tests need a runnable Chromium and a quiet machine. They are skipped on CI.
- Local development expects the main repository checked out at `../../Vantaloom-ui`: the Go SDK, the generated protocol code and the interface SDK come from there.
- Built and released across 6 platforms (`linux/darwin/windows × amd64/arm64`) by the shared release workflow (`release-plugin.yml` on the `plugin-sdk` branch of `Vantaloom/Vantaloom-plugins`).
