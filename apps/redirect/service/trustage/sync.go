// Package trustage registers redirect schedules with the platform scheduler.
// The setup job calls SyncWorkflows. Runtime never starts a timer.
package trustage

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing/fstest"

	"github.com/antinvestor/common/v3"
	"github.com/antinvestor/common/v3/connection"
	"github.com/antinvestor/common/v3/servicecatalog"
	"github.com/antinvestor/service-trustage/client/workflows"
	"github.com/antinvestor/service-trustage/gen/go/workflow/v1/workflowv1connect"
)

//go:embed workflows/*.json
var workflowFS embed.FS

// StepName is the setup step that registers schedules.
const StepName = "workflows"

// EndpointPlaceholder is replaced with this service's base URL before sync.
const EndpointPlaceholder = "${SERVICE_ENDPOINT}"

const (
	defaultTrustageURL = "http://service-trustage.trustage.svc:80"
	gatewayPath        = "/trustage"
	defaultNamespace   = "platform"
	namespaceFile      = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
)

// SelfEndpoint is the base URL Trustage calls this service on.
func SelfEndpoint(service string) string {
	if override := strings.TrimSpace(os.Getenv("TRUSTAGE_CALLBACK_ENDPOINT")); override != "" {
		return strings.TrimRight(override, "/")
	}
	if audience := strings.TrimSpace(os.Getenv("OAUTH2_RESOURCE_AUDIENCE")); strings.HasPrefix(audience, "https://") ||
		strings.HasPrefix(audience, "http://") {
		return strings.TrimRight(audience, "/")
	}
	namespace := defaultNamespace
	if raw, err := os.ReadFile(namespaceFile); err == nil && strings.TrimSpace(string(raw)) != "" {
		namespace = strings.TrimSpace(string(raw))
	}
	return "http://" + service + "." + namespace + ".svc:80"
}

// SyncWorkflows create-or-activates the embedded schedules. required is true
// for a secure deploy so a service whose retention never registers fails setup.
// Local development with no Trustage URL is a no-op when required is false.
func SyncWorkflows(ctx context.Context, cfg any, service string, required bool) error {
	trustageURL := strings.TrimSpace(os.Getenv("TRUSTAGE_URL"))
	if trustageURL == "" {
		trustageURL = strings.TrimSpace(os.Getenv("TRUSTAGE_SERVICE_URI"))
	}
	if trustageURL == "" {
		if !required {
			return nil
		}
		trustageURL = defaultTrustageURL
		if base := strings.TrimRight(strings.TrimSpace(os.Getenv("OAUTH2_AUDIENCE_BASE_URL")), "/"); base != "" {
			trustageURL = base + gatewayPath
		}
	}

	cli, err := connection.NewServiceClient(ctx, cfg, common.ServiceTarget{
		Endpoint:  trustageURL,
		ServiceID: servicecatalog.ServiceTrustage,
	}, workflowv1connect.NewWorkflowServiceClient)
	if err != nil {
		return fmt.Errorf("trustage workflow client: %w", err)
	}
	sub, err := fs.Sub(workflowFS, "workflows")
	if err != nil {
		return fmt.Errorf("workflow fs: %w", err)
	}
	rewritten, err := withEndpoint(sub, SelfEndpoint(service))
	if err != nil {
		return err
	}
	if err = workflows.SyncFromFS(ctx, cli, rewritten); err != nil {
		return fmt.Errorf("sync trustage workflows: %w", err)
	}
	return nil
}

func withEndpoint(fsys fs.FS, endpoint string) (fs.FS, error) {
	out := fstest.MapFS{}
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		raw, readErr := fs.ReadFile(fsys, path)
		if readErr != nil {
			return readErr
		}
		out[path] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(string(raw), EndpointPlaceholder, endpoint))}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("rewrite workflow endpoints: %w", err)
	}
	return out, nil
}
