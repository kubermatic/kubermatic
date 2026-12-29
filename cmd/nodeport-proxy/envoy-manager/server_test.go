/*
Copyright 2026 The Kubermatic Kubernetes Platform contributors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"net"
	"testing"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	clusterservice "github.com/envoyproxy/go-control-plane/envoy/service/cluster/v3"
	discoverygrpc "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	"github.com/envoyproxy/go-control-plane/pkg/cache/types"
	cachev3 "github.com/envoyproxy/go-control-plane/pkg/cache/v3"
	resourcev3 "github.com/envoyproxy/go-control-plane/pkg/resource/v3"
)

func TestStartReturnsOnContextCancel(t *testing.T) {
	const nodeName = "kube"

	log := zap.NewNop().Sugar()

	snapshotCache := cachev3.NewSnapshotCache(true, cachev3.IDHash{}, log)
	snapshot, err := cachev3.NewSnapshot("1", map[resourcev3.Type][]types.Resource{resourcev3.ClusterType: {}})
	if err != nil {
		t.Fatalf("failed to build snapshot: %v", err)
	}
	if err := snapshotCache.SetSnapshot(t.Context(), nodeName, snapshot); err != nil {
		t.Fatalf("failed to set snapshot: %v", err)
	}

	// reserve a free port, Start takes an address and not a listener
	var lc net.ListenConfig
	lis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to find a free port: %v", err)
	}
	address := lis.Addr().String()
	if err := lis.Close(); err != nil {
		t.Fatalf("failed to release the port: %v", err)
	}

	srv := Server{
		Log:           log,
		ListenAddress: address,
		Cache:         snapshotCache,
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- srv.Start(ctx)
	}()

	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("failed to create gRPC client: %v", err)
	}
	defer conn.Close()

	// WaitForReady blocks until the server is up, so without a timeout the
	// test would hang if Start fails early
	streamCtx, cancelStream := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelStream()

	// Envoy keeps its xDS streams open for as long as it runs, so the
	// server must stop while a client still has a stream open
	stream, err := clusterservice.NewClusterDiscoveryServiceClient(conn).StreamClusters(streamCtx, grpc.WaitForReady(true))
	if err != nil {
		t.Fatalf("failed to open xDS stream: %v", err)
	}
	if err := stream.Send(&discoverygrpc.DiscoveryRequest{
		Node:    &corev3.Node{Id: nodeName},
		TypeUrl: resourcev3.ClusterType,
	}); err != nil {
		t.Fatalf("failed to send discovery request: %v", err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatalf("failed to receive discovery response: %v", err)
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return within 5s after its context was cancelled")
	}
}
