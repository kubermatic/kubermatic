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

package etcd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	client "go.etcd.io/etcd/client/v3"
	"go.uber.org/zap"
	"google.golang.org/grpc"
)

type snapshotServer struct {
	etcdserverpb.UnimplementedMaintenanceServer
	data []byte
}

func (s *snapshotServer) Snapshot(_ *etcdserverpb.SnapshotRequest, stream etcdserverpb.Maintenance_SnapshotServer) error {
	return stream.Send(&etcdserverpb.SnapshotResponse{Blob: s.data})
}

func TestCreateUncompressedSnapshot(t *testing.T) {
	// etcd streams pages followed by a checksum.
	page := bytes.Repeat([]byte{1}, 4096)
	sum := sha256.Sum256(page)
	data := append(page, sum[:]...)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	etcdserverpb.RegisterMaintenanceServer(server, &snapshotServer{data: data})
	t.Cleanup(server.Stop)
	go func() {
		if err := server.Serve(listener); err != nil && err != grpc.ErrServerStopped {
			t.Errorf("serve snapshot: %v", err)
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	config := client.Config{Endpoints: []string{listener.Addr().String()}}
	file := filepath.Join(t.TempDir(), "snapshot.db")
	if err := CreateSnapshot(ctx, zap.NewNop().Sugar(), config, &SnapshotOptions{File: file}); err != nil {
		t.Errorf("uncompressed snapshot: %v", err)
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("snapshot contents differ: read %d bytes, want %d", len(got), len(data))
	}
}
