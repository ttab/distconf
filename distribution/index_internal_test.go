package distribution

import (
	"strings"
	"testing"

	distributionv1 "github.com/ttab/elephant-public-api/elephant/distribution/v1"
	"google.golang.org/protobuf/proto"
)

// An index block that sets nothing is sent as no block at all: the service
// returns a type on the defaults without one, so an empty message would be
// a diff on every plan.
func TestIndexToRPCEmptyIsNil(t *testing.T) {
	if got := indexToRPC(nil); got != nil {
		t.Errorf("an absent block was sent as %v", got)
	}

	if got := indexToRPC(&IndexConfig{}); got != nil {
		t.Errorf("an empty block was sent as %v", got)
	}
}

func TestIndexToRPC(t *testing.T) {
	got := indexToRPC(&IndexConfig{
		Partition:      PartitionMonth,
		Archive:        ArchiveNone,
		Rollup:         "0d",
		Grace:          "14d",
		Recent:         "7d",
		Shards:         2,
		ArchiveVectors: ArchiveVectorsOnDisk,
		Retention:      "2y",
	})

	want := &distributionv1.TypeIndexSettings{
		Partition:      "month",
		Archive:        "none",
		Rollup:         "0d",
		Grace:          "14d",
		Recent:         "7d",
		Shards:         2,
		ArchiveVectors: "on_disk",
		Retention:      "2y",
	}

	if !proto.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The plan compares the index block like any other type setting: a change
// is an update with an index line, and an unchanged block, or none on
// either side, is no change at all.
func TestPlanTypesIndexDiff(t *testing.T) {
	conf := &Config{
		Documents: []DocumentConfig{{
			Type:   "tt/rss-item",
			Anchor: AnchorFirstPublished,
			Index: &IndexConfig{
				Partition: PartitionMonth,
				Grace:     "14d",
			},
		}},
	}

	desired, _ := planTypes(conf, nil)

	if len(desired) != 1 {
		t.Fatalf("got %d desired types, want 1", len(desired))
	}

	sent := desired[0].GetConfiguration().GetIndex()
	if sent.GetPartition() != "month" || sent.GetGrace() != "14d" {
		t.Fatalf("the payload carries the index block as %v", sent)
	}

	active := map[string]*distributionv1.ConfigGenerationType{
		"tt/rss-item": desired[0],
	}

	_, changes := planTypes(conf, active)
	if len(changes) != 0 {
		t.Errorf("an applied index block plans %d changes: %v",
			len(changes), describeChanges(changes))
	}

	conf.Documents[0].Index.Grace = "1m"

	_, changes = planTypes(conf, active)
	if len(changes) != 1 {
		t.Fatalf("a changed grace plans %d changes, want 1", len(changes))
	}

	_, message := changes[0].Describe()

	if !strings.Contains(message,
		"index: partition=month grace=14d => partition=month grace=1m") {
		t.Errorf("the change reads %q", message)
	}

	conf.Documents[0].Index = nil

	_, changes = planTypes(conf, active)
	if len(changes) != 1 {
		t.Fatalf("a removed block plans %d changes, want 1", len(changes))
	}

	_, message = changes[0].Describe()

	if !strings.Contains(message, "=> defaults") {
		t.Errorf("the removal reads %q", message)
	}
}
