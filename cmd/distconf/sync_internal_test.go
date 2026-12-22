package main

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"
	distributionv1 "github.com/ttab/elephant-public-api/elephant/distribution/v1"
)

// fakeSyncServer keeps one desired state per source. A legacy server
// discards the source field, as a server built before per-source sync
// control does, and acts on the primary while naming no source.
type fakeSyncServer struct {
	legacy bool
	// legacyOnSet makes the server legacy from the first SetSyncState
	// on: a write landing on an older pod mid rolling deploy.
	legacyOnSet bool
	desired     map[string]string
	sets        []string
}

const testPrimary = "editorial-ecms"

func (f *fakeSyncServer) resolve(source string) string {
	if f.legacy || source == "" {
		return testPrimary
	}

	return source
}

func (f *fakeSyncServer) SetSyncState(
	_ context.Context, req *connect.Request[distributionv1.SetSyncStateRequest],
) (*connect.Response[distributionv1.SetSyncStateResponse], error) {
	if f.legacyOnSet {
		f.legacy = true
	}

	source := f.resolve(req.Msg.Source)

	f.desired[source] = req.Msg.Desired
	f.sets = append(f.sets, source)

	return connect.NewResponse(&distributionv1.SetSyncStateResponse{}), nil
}

func (f *fakeSyncServer) GetSyncStatus(
	_ context.Context, req *connect.Request[distributionv1.GetSyncStatusRequest],
) (*connect.Response[distributionv1.GetSyncStatusResponse], error) {
	source := f.resolve(req.Msg.Source)

	res := distributionv1.GetSyncStatusResponse{
		Desired: f.desired[source],
	}

	if !f.legacy {
		res.Source = source
	}

	return connect.NewResponse(&res), nil
}

func newFakeSyncServer() *fakeSyncServer {
	return &fakeSyncServer{desired: map[string]string{
		testPrimary:      syncStatePaused,
		"emergency-ecms": syncStatePaused,
	}}
}

func TestSetSyncStateOfANamedSource(t *testing.T) {
	f := newFakeSyncServer()

	err := setSyncState(t.Context(), f, "emergency-ecms", syncStateRunning)
	if err != nil {
		t.Fatalf("set sync state: %v", err)
	}

	if f.desired["emergency-ecms"] != syncStateRunning ||
		f.desired[testPrimary] != syncStatePaused {
		t.Errorf("got the states %v", f.desired)
	}
}

// A server that predates per-source sync control would act on the
// primary: the write is never sent to it.
func TestSetSyncStateRefusesALegacyServer(t *testing.T) {
	f := newFakeSyncServer()
	f.legacy = true

	err := setSyncState(t.Context(), f, "emergency-ecms", syncStateRunning)
	if err == nil || !strings.Contains(err.Error(), "predates") {
		t.Fatalf("got the error %v, want a refusal of the server", err)
	}

	if len(f.sets) != 0 {
		t.Errorf("the write was sent, to %v", f.sets)
	}

	if f.desired[testPrimary] != syncStatePaused {
		t.Errorf("the primary was set to %q", f.desired[testPrimary])
	}
}

// A write that lands on an older pod than the check did is reported, not
// claimed as done.
func TestSetSyncStateReportsAWriteThatMissedTheSource(t *testing.T) {
	f := newFakeSyncServer()
	f.legacyOnSet = true

	err := setSyncState(t.Context(), f, "emergency-ecms", syncStateRunning)
	if err == nil || !strings.Contains(err.Error(), "primary") {
		t.Fatalf("got the error %v, want the write reported", err)
	}
}

// The primary, named by leaving the source empty, needs no confirmation:
// every server acts on it.
func TestSetSyncStateOfThePrimaryOnALegacyServer(t *testing.T) {
	f := newFakeSyncServer()
	f.legacy = true

	err := setSyncState(t.Context(), f, "", syncStateRunning)
	if err != nil {
		t.Fatalf("set sync state: %v", err)
	}

	if f.desired[testPrimary] != syncStateRunning {
		t.Errorf("got the states %v", f.desired)
	}
}

func TestConfirmedSyncStatus(t *testing.T) {
	f := newFakeSyncServer()

	status, err := confirmedSyncStatus(t.Context(), f, "emergency-ecms")
	if err != nil {
		t.Fatalf("get status: %v", err)
	}

	if status.Source != "emergency-ecms" {
		t.Errorf("got the source %q", status.Source)
	}

	f.legacy = true

	_, err = confirmedSyncStatus(t.Context(), f, "emergency-ecms")
	if err == nil {
		t.Fatal("a status of the primary was reported as the named source's")
	}

	_, err = confirmedSyncStatus(t.Context(), f, "")
	if err != nil {
		t.Errorf("status of the primary on a legacy server: %v", err)
	}
}
