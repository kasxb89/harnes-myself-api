package model

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
)

func clientDisplayCacheSetRaw(tb testing.TB, raw string) func(string) {
	tb.Helper()
	common.OptionMapRWMutex.Lock()
	old, existed := common.OptionMap[ModelConfigurationKey]
	wasNil := common.OptionMap == nil
	if common.OptionMap == nil {
		common.OptionMap = make(map[string]string)
	}
	common.OptionMap[ModelConfigurationKey] = raw
	common.OptionMapRWMutex.Unlock()
	tb.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		defer common.OptionMapRWMutex.Unlock()
		if wasNil {
			common.OptionMap = nil
		} else if existed {
			common.OptionMap[ModelConfigurationKey] = old
		} else {
			delete(common.OptionMap, ModelConfigurationKey)
		}
	})
	return func(next string) {
		common.OptionMapRWMutex.Lock()
		common.OptionMap[ModelConfigurationKey] = next
		common.OptionMapRWMutex.Unlock()
	}
}

func clientDisplayCacheDocument(tb testing.TB, names map[string]string, padding int) string {
	tb.Helper()
	doc := emptyModelConfigurationDocument()
	for name, label := range names {
		doc.Published[name] = PublishedModelConfiguration{Version: "synthetic-version", Definition: ModelConfiguration{
			ModelName: name, Kind: "text", DisplayName: label,
			Parameters: map[string]any{"description": strings.Repeat("x", padding)},
		}}
	}
	b, err := common.Marshal(doc)
	if err != nil {
		tb.Fatal(err)
	}
	return string(b)
}

func TestClientModelDisplayNameWarmLookupAllocations(t *testing.T) {
	names := make(map[string]string, 84)
	for i := range 84 {
		names[fmt.Sprintf("synthetic-model-%02d", i)] = fmt.Sprintf("Synthetic label %02d", i)
	}
	clientDisplayCacheSetRaw(t, clientDisplayCacheDocument(t, names, 4096))
	if got := ClientModelDisplayName("synthetic-model-42"); got != "Synthetic label 42" {
		t.Fatalf("warm-up display = %q", got)
	}
	allocs := testing.AllocsPerRun(10, func() {
		if ClientModelDisplayName("synthetic-model-42") != "Synthetic label 42" {
			panic("display label changed during measured lookup")
		}
	})
	if allocs > 4 {
		t.Fatalf("warm scalar lookup allocated %.0f objects; it must not decode the full 84-model document per label", allocs)
	}
}

func TestClientModelDisplayNameRawChangesAndFallbacks(t *testing.T) {
	const id = "synthetic-display-a"
	set := clientDisplayCacheSetRaw(t, clientDisplayCacheDocument(t, map[string]string{id: "Original"}, 0))
	if got := ClientModelDisplayName(id); got != "Original" {
		t.Fatalf("original = %q", got)
	}
	set(clientDisplayCacheDocument(t, map[string]string{id: "Renamed"}, 0))
	if got := ClientModelDisplayName(id); got != "Renamed" {
		t.Fatalf("same-ID rename = %q", got)
	}
	set(clientDisplayCacheDocument(t, map[string]string{"replacement": "Replacement"}, 0))
	if got := ClientModelDisplayName(id); got != id {
		t.Fatalf("removed record retained old label: %q", got)
	}
	set(clientDisplayCacheDocument(t, map[string]string{id: ""}, 0))
	if got := ClientModelDisplayName(id); got != "" {
		t.Fatalf("declared empty label must remain empty: %q", got)
	}
	// Synthetic definitions above are disabled. Display naming never enables or
	// filters a record; availability is the catalog/admission layer's decision.
	set(clientDisplayCacheDocument(t, map[string]string{id: "Disabled label"}, 0))
	if got := ClientModelDisplayName(id); got != "Disabled label" {
		t.Fatalf("disabled presentation label = %q", got)
	}
	if got := ClientModelDisplayName("MiniMax-H3"); got != "mt-MiniMax-H3" {
		t.Fatalf("unmanaged legacy fallback = %q", got)
	}
	for _, raw := range []string{
		"", "{", `{"schema_version":2,"published":{}}`,
		`{"schema_version":1,"published":null}`,
		`{"schema_version":1,"published":{"synthetic-display-a":{"definition":{"display_name":"Must not leak","context_window":"invalid"}}}}`,
		`{"schema_version":1,"published":{"synthetic-display-a":{"definition":{"display_name":"Must not leak"}}},"drafts":{"unpublished":{"definition":{"context_window":"invalid"}}}}`,
		strings.Repeat(" ", MaxModelConfigurationBytes+1),
	} {
		set(raw)
		if got := ClientModelDisplayName(id); got != id {
			t.Fatalf("invalid/absent raw retained label %q (bytes=%d)", got, len(raw))
		}
		if got := ClientModelDisplayName("MiniMax-H3"); got != "mt-MiniMax-H3" {
			t.Fatalf("invalid/absent raw changed fallback %q", got)
		}
	}
	set(clientDisplayCacheDocument(t, map[string]string{id: "Recovered"}, 0))
	if got := ClientModelDisplayName(id); got != "Recovered" {
		t.Fatalf("valid replacement after invalid raw = %q", got)
	}
}

func TestClientModelDisplayNameDoesNotShareMutableConfigurations(t *testing.T) {
	const id = "synthetic-display-owned"
	clientDisplayCacheSetRaw(t, clientDisplayCacheDocument(t, map[string]string{id: "Original owned label"}, 8))
	_ = ClientModelDisplayName(id)
	first, err := CurrentPublishedModelConfigurations()
	if err != nil {
		t.Fatal(err)
	}
	record := first[id]
	record.Definition.DisplayName = "Locally changed"
	record.Definition.Parameters["description"] = "Locally changed"
	first[id] = record
	if got := ClientModelDisplayName(id); got != "Original owned label" {
		t.Fatalf("caller-owned record changed cached scalar: %q", got)
	}
	second, err := CurrentPublishedModelConfigurations()
	if err != nil {
		t.Fatal(err)
	}
	if second[id].Definition.DisplayName != "Original owned label" || second[id].Definition.Parameters["description"] != "xxxxxxxx" {
		t.Fatal("CurrentPublishedModelConfigurations no longer returns independent records")
	}
}

func TestClientModelDisplayNameConcurrentRawReplacement(t *testing.T) {
	const id = "synthetic-display-concurrent"
	rawA := clientDisplayCacheDocument(t, map[string]string{id: "Label A"}, 512)
	rawB := clientDisplayCacheDocument(t, map[string]string{id: "Label B"}, 512)
	set := clientDisplayCacheSetRaw(t, rawA)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			<-start
			for range 200 {
				got := ClientModelDisplayName(id)
				if got != "Label A" && got != "Label B" {
					t.Errorf("lookup returned unrelated snapshot %q", got)
					return
				}
				if ClientModelDisplayName("synthetic-absent") != "synthetic-absent" {
					t.Error("unmanaged model inherited another model's label")
					return
				}
			}
		})
	}
	wg.Go(func() {
		<-start
		for range 100 {
			set(rawB)
			set(rawA)
		}
	})
	close(start)
	wg.Wait()
	set(rawB)
	if got := ClientModelDisplayName(id); got != "Label B" {
		t.Fatalf("final current raw = %q", got)
	}
}

func BenchmarkClientModelDisplayNameWarm(b *testing.B) {
	names := make(map[string]string, 84)
	for i := range 84 {
		names[fmt.Sprintf("synthetic-model-%02d", i)] = fmt.Sprintf("Synthetic label %02d", i)
	}
	clientDisplayCacheSetRaw(b, clientDisplayCacheDocument(b, names, 4096))
	_ = ClientModelDisplayName("synthetic-model-42")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = ClientModelDisplayName("synthetic-model-42")
	}
}
