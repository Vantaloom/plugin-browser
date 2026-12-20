// Binary `vantaloom-plugin-browser` serves `BrowserService` (the workbench's browser tabs) and, on the same pages,
// the agents' browser tools (`HarnessCapabilityService`, provides `harness.capability.browser`) out-of-process over
// stdio Yamux.
package main

import (
	"net/http"

	"vantaloom.dev/plugins/browser/service"
	"vantaloom.dev/proto/gen/vantaloom/harness/v1/harnessv1connect"
	"vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1/acp_hostv1connect"
	"vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1/browserv1connect"
	"vantaloom.dev/proto/gen/vantaloom/resources/v1/resourcesv1connect"
	"vantaloom.dev/proto/gen/vantaloom/storage/v1/storagev1connect"
	"vantaloom.dev/sdk/go/plugin"
	"vantaloom.dev/sdk/go/transport"
)

func main() {
	plugin.Run("builtin.browser-sessions", func(env plugin.RuntimeEnv, scope *plugin.Scope, mux *http.ServeMux) error {
		svc, err := service.NewHandler(scope.Context(), service.Options{
			Env:     env,
			DataDir: env.DataDir,
		})
		if err != nil {
			return err
		}
		scope.OnDispose(func() {
			svc.Close()
		})
		path, h := browserv1connect.NewBrowserServiceHandler(svc, transport.DefaultHandlerOptions()...)
		mux.Handle(path, h)
		capPath, capHandler := harnessv1connect.NewHarnessCapabilityServiceHandler(service.NewAgentTools(svc), transport.DefaultHandlerOptions()...)
		mux.Handle(capPath, capHandler)
		// Storage usage (L53): reached through the `storage.usage.browser` capability, not a route.
		usagePath, usageHandler := storagev1connect.NewStorageUsageProviderServiceHandler(service.NewStorageUsage(env.DataDir), transport.DefaultHandlerOptions()...)
		mux.Handle(usagePath, usageHandler)
		// Process ownership (L72): Chromium for the task manager, reached through `resources.processes.browser`.
		ownerPath, ownerHandler := resourcesv1connect.NewProcessOwnerServiceHandler(service.NewProcessOwner(svc), transport.DefaultHandlerOptions()...)
		mux.Handle(ownerPath, ownerHandler)
		// Lingering browser takeover reminder per user turn (L94): reached through `agent.turn-context.browser`.
		tcPath, tcHandler := acp_hostv1connect.NewAgentTurnContextServiceHandler(service.NewTurnContext(svc), transport.DefaultHandlerOptions()...)
		mux.Handle(tcPath, tcHandler)
		return nil
	})
}
