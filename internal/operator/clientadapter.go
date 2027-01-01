package operator

import (
	"context"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	opclient "github.com/Hikyo-Org/hikyo/internal/operator/client"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

// deliveryClient is the fetch and status-report surface the reconciler depends
// on. The concrete *opclient.Client satisfies it; tests inject a stub against an
// httptest server so the reconciler is exercised without a real Hikyo server.
type deliveryClient interface {
	PostQuantum() bool
	Fetch(ctx context.Context, r opclient.FetchRequest) (*opclient.DeliveryResponse, opclient.Outcome, error)
	Capabilities(ctx context.Context) ([]string, error)
	Report(ctx context.Context, org, project, environment, bearer string, body apigen.DeliveryTargetReportRequest) (int, error)
	Tombstone(ctx context.Context, org, project, environment, bearer string, body apigen.DeliveryTargetTombstoneRequest) (int, error)
}

// defaultClientFactory builds a deliveryClient for one instance's URL, CA bundle
// and TLS profile. The reconciler's NewClientForURL hook defaults to this.
func defaultClientFactory(rawURL string, caBundlePEM []byte, profile tlspolicy.Profile) (deliveryClient, error) {
	c, err := opclient.NewClient(rawURL, caBundlePEM, "hikyo-operator/"+Version, opclient.WithTLSProfile(profile))
	if err != nil {
		return nil, err // never a non-nil interface around a nil *Client
	}
	return c, nil
}
