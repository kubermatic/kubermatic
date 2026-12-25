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

package server

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestStartReturnsWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	result := make(chan error, 1)
	go func() {
		result <- New("127.0.0.1:0").Start(ctx)
	}()

	// cancelling before or after the server listens must both return nil,
	// the pause only makes the serving case the likely one
	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("Start returned an error after its context was cancelled: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return within 10s after its context was cancelled")
	}
}

func TestStartFailsWhenAddressIsInUse(t *testing.T) {
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	defer listener.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	result := make(chan error, 1)
	go func() {
		result <- New(listener.Addr().String()).Start(ctx)
	}()

	select {
	case err := <-result:
		if err == nil {
			t.Fatal("Start returned no error although the address is in use")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return although the address is in use")
	}
}
