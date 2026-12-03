package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	utilversion "k8s.io/apimachinery/pkg/util/version"
)

// ServiceVersions identifies the CLI and API server that answered one status
// request. Equal versions do not qualify a host or certify a runtime release.
type ServiceVersions struct{ Client, Server string }

// ServiceVersions reads only version fields from Apple's structured status
// and never starts the runtime. A mismatch is returned as data for diagnosis.
func (c *Client) ServiceVersions(ctx context.Context) (ServiceVersions, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, err := c.readPrivateJSON(ctx, "system", "status", "--format", "json")
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, errPrivateOutputLimit) {
			return ServiceVersions{}, fmt.Errorf("reading Apple runtime versions: %w", err)
		}
		return ServiceVersions{}, errors.New("cannot read Apple runtime versions; check that the service is running and the CLI supports system status --format json")
	}
	return parseServiceVersions(data)
}

func parseServiceVersions(data []byte) (ServiceVersions, error) {
	type component struct {
		AppName string `json:"appName"`
		Version string `json:"version"`
	}
	var payload struct {
		Status string    `json:"status"`
		Client component `json:"client"`
		Server component `json:"server"`
	}
	invalid := errors.New("Apple runtime did not return a running client and server with readable versions")
	if len(data) > privateOutputLimit || json.Unmarshal(data, &payload) != nil || payload.Status != "running" || payload.Client.AppName != "container" || payload.Server.AppName != "container-apiserver" {
		return ServiceVersions{}, invalid
	}
	normalize := func(s string) (string, bool) {
		if len(s) > 128 {
			return "", false
		}
		v, err := utilversion.ParseSemantic(s)
		if err != nil {
			return "", false
		}
		return v.String(), true
	}
	client, cok := normalize(payload.Client.Version)
	server, sok := normalize(payload.Server.Version)
	if !cok || !sok {
		return ServiceVersions{}, invalid
	}
	return ServiceVersions{Client: client, Server: server}, nil
}
