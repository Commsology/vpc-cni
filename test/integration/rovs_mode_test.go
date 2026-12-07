//go:build rovs_integration

package integration

import (
	"context"
	"os"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
)

func TestROVSClient_IsAvailable(t *testing.T) {
	endpoint := os.Getenv("ROVS_API_ENDPOINT")
	if endpoint == "" {
		t.Skip("ROVS_API_ENDPOINT not set, skipping ROVS integration test")
	}

	client, err := rovs.NewClient(rovs.ROVSClientConfig{
		Endpoint:  endpoint,
		ClusterID: os.Getenv("ROVS_CLUSTER_ID"),
		Region:    os.Getenv("ROVS_REGION"),
	})
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}

	if client.IsAvailable(context.Background()) {
		t.Log("ROVS API is available")
	} else {
		t.Log("ROVS API is NOT available (expected for stub)")
	}
}

func TestROVSClient_ListAttachments(t *testing.T) {
	endpoint := os.Getenv("ROVS_API_ENDPOINT")
	if endpoint == "" {
		t.Skip("ROVS_API_ENDPOINT not set, skipping ROVS integration test")
	}
	clusterID := os.Getenv("ROVS_CLUSTER_ID")

	client, err := rovs.NewClient(rovs.ROVSClientConfig{
		Endpoint:  endpoint,
		ClusterID: clusterID,
		Region:    os.Getenv("ROVS_REGION"),
	})
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}

	attachments, err := client.ListAttachments(context.Background(), clusterID)
	if err != nil {
		t.Logf("ListAttachments() returned expected error: %v", err)
		return
	}
	t.Logf("ListAttachments() returned %d attachments", len(attachments))
}
