package app

import (
	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
	"testing"
)

func TestSettingsSessionComputeComesFromHealth(t *testing.T) {
	var st views.SettingsState
	for _, which := range []string{"go-session-v2", "go-stable-v1", "go-pure-v1", "node", ""} {
		applyHealthAbout(&st, &client.Health{Gateway: client.GatewayHealth{ModelTransport: "go", CatalogTransport: "node", SessionCompute: which}})
		if st.SessionCompute != which || st.ModelTransport != "go" || st.CatalogTransport != "node" {
			t.Fatalf("unexpected selected owners: %q/%q/%q", st.SessionCompute, st.ModelTransport, st.CatalogTransport)
		}
	}
}
