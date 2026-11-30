package gcp

import "testing"

// Real catalog descriptions seen on 2026-11-30 (public list prices).
func TestPlaceRankPicksTheRegionsPlace(t *testing.T) {
	rank := placeRank("europe-north1")
	fin := sku{ID: "2F19-4A66-2DCC", Desc: "Backup for GKE management V2 in Finland"}
	sto := sku{ID: "5292-B3C4-6B7C", Desc: "Backup for GKE management V2 in Stockholm"}
	if rank(&fin) >= rank(&sto) {
		t.Fatalf("Finland %d, Stockholm %d: want Finland first for europe-north1", rank(&fin), rank(&sto))
	}
	if placeRank("mars-central1") != nil {
		t.Error("unknown region: want nil rank")
	}
}

func TestStorageRegionsForMultiRegions(t *testing.T) {
	if got := storageRegions("eu"); len(got) != 2 || got[1] != "europe" {
		t.Errorf("eu: %v", got)
	}
	if got := storageRegions("europe-north1"); len(got) != 1 {
		t.Errorf("region: %v", got)
	}
}
