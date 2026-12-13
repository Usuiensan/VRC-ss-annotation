package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

type fakeEagle struct {
	mu           sync.Mutex
	library      string
	items        []eagleListItem
	addCalls     int
	broken       bool
	maxPageSize  int
	enableV1List bool
	v1Calls      int
	v2Calls      int
	onV2Get      func(fake *fakeEagle, offset, limit int) (items []eagleListItem, total int, handled bool)
	server       *httptest.Server
}

func newFakeEagle(t *testing.T) *fakeEagle {
	t.Helper()
	library := filepath.Join(t.TempDir(), "Test.library")
	if err := os.MkdirAll(filepath.Join(library, "images"), 0700); err != nil {
		t.Fatal(err)
	}
	fake := &fakeEagle{library: library}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serveHTTP))
	t.Cleanup(fake.server.Close)
	return fake
}

func (fake *fakeEagle) addOriginal(t *testing.T, id, name string, content []byte) {
	t.Helper()
	fake.mu.Lock()
	defer fake.mu.Unlock()
	itemDir := filepath.Join(fake.library, "images", id+".info")
	if err := os.MkdirAll(itemDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(itemDir, name), content, 0600); err != nil {
		t.Fatal(err)
	}
	fake.items = append(fake.items, eagleListItem{ID: id, Name: name[:len(name)-len(filepath.Ext(name))], Ext: filepath.Ext(name)[1:]})
}

func (fake *fakeEagle) serveHTTP(w http.ResponseWriter, r *http.Request) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if fake.broken && r.URL.Path == "/api/v2/item/get" {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	switch r.URL.Path {
	case "/api/v2/library/info":
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"path": fake.library}})
	case "/api/v2/item/get":
		// Mirror the real Eagle build used by the owner: any "fields"
		// parameter makes this endpoint fail with 500 (verified
		// 2026-11-14; fields=id alone reproduced it). The index must
		// therefore list items without requesting specific fields.
		if r.URL.Query().Has("fields") {
			http.Error(w, "fields parameter unsupported", http.StatusInternalServerError)
			return
		}
		fake.v2Calls++
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 50
		}
		if fake.maxPageSize > 0 && limit > fake.maxPageSize {
			limit = fake.maxPageSize
		}
		if fake.onV2Get != nil {
			if page, total, handled := fake.onV2Get(fake, offset, limit); handled {
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"data": page, "total": total}})
				return
			}
		}
		end := offset + limit
		if end > len(fake.items) {
			end = len(fake.items)
		}
		var page []eagleListItem
		if offset < len(fake.items) {
			page = append(page, fake.items[offset:end]...)
		} else {
			page = []eagleListItem{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"data": page, "total": len(fake.items)}})
	case "/api/item/list":
		if !fake.enableV1List {
			http.NotFound(w, r)
			return
		}
		fake.v1Calls++
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 200
		}
		end := offset + limit
		if end > len(fake.items) {
			end = len(fake.items)
		}
		var page []eagleListItem
		if offset < len(fake.items) {
			page = append(page, fake.items[offset:end]...)
		} else {
			page = []eagleListItem{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": page})
	case "/api/v2/item/add":
		var request eagleAddRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fake.addCalls++
		id := fmt.Sprintf("NEW%04d", fake.addCalls)
		original, err := os.ReadFile(request.Path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		name := filepath.Base(request.Path)
		itemDir := filepath.Join(fake.library, "images", id+".info")
		if err := os.MkdirAll(itemDir, 0700); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := os.WriteFile(filepath.Join(itemDir, name), original, 0600); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fake.items = append(fake.items, eagleListItem{ID: id, Name: request.Name, Ext: filepath.Ext(name)[1:]})
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"id": id}})
	default:
		http.NotFound(w, r)
	}
}

func newTestIndex(t *testing.T, fake *fakeEagle) *eagleHashIndex {
	t.Helper()
	idx, err := openEagleHashIndex(filepath.Join(t.TempDir(), "index.sqlite"), fake.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.db.Close() })
	appConfig = getDefaultConfig()
	appConfig.Eagle.BaseURL = fake.server.URL
	idx.listRetryDelay = 0
	return idx
}

func writeTestImage(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEagleHashIndexSkipsImportedImagesAcrossPaths(t *testing.T) {
	fake := newFakeEagle(t)
	fake.addOriginal(t, "OLD1", "original.png", []byte("same bytes"))
	idx := newTestIndex(t, fake)

	copyPath := writeTestImage(t, "renamed.png", []byte("same bytes"))
	result, err := idx.Import(PhotoRecord{SourcePath: copyPath, SourceType: SourceTypePhoto})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Duplicate || result.ItemID != "OLD1" || fake.addCalls != 0 {
		t.Fatalf("expected duplicate without Eagle API add: %+v, adds=%d", result, fake.addCalls)
	}
	if !isTerminalSuccess(processingStatusDuplicate) {
		t.Fatal("duplicate status must be considered terminal")
	}
}

func TestEagleHashIndexImportsNewImagesOnce(t *testing.T) {
	fake := newFakeEagle(t)
	idx := newTestIndex(t, fake)
	one := writeTestImage(t, "first.png", []byte("new image"))
	two := writeTestImage(t, "second.png", []byte("new image"))
	var wg sync.WaitGroup
	results := make([]eagleImportResult, 2)
	errs := make([]error, 2)
	for i, path := range []string{one, two} {
		wg.Add(1)
		go func(i int, path string) {
			defer wg.Done()
			results[i], errs[i] = idx.Import(PhotoRecord{SourcePath: path, SourceType: SourceTypePhoto})
		}(i, path)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || fake.addCalls != 1 {
		t.Fatalf("concurrent import: results=%+v errors=%v adds=%d", results, errs, fake.addCalls)
	}
	if results[0].Duplicate == results[1].Duplicate {
		t.Fatalf("one image should be imported, the other skipped: %+v", results)
	}
}

func TestEagleHashIndexDoesNotConflateSameNameOrSize(t *testing.T) {
	fake := newFakeEagle(t)
	fake.addOriginal(t, "OLD1", "same.png", []byte("AAAA"))
	idx := newTestIndex(t, fake)
	other := writeTestImage(t, "same.png", []byte("BBBB"))
	result, err := idx.Import(PhotoRecord{SourcePath: other, SourceType: SourceTypePhoto})
	if err != nil || result.Duplicate || fake.addCalls != 1 {
		t.Fatalf("different contents must import: %+v, %v, adds=%d", result, err, fake.addCalls)
	}
}

func TestEagleHashIndexReconcilesDeletions(t *testing.T) {
	fake := newFakeEagle(t)
	fake.addOriginal(t, "OLD1", "original.png", []byte("same bytes"))
	idx := newTestIndex(t, fake)
	if err := idx.Sync(false); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.items = nil
	fake.mu.Unlock()
	if err := idx.Sync(true); err != nil {
		t.Fatal(err)
	}
	copyPath := writeTestImage(t, "new.png", []byte("same bytes"))
	result, err := idx.Import(PhotoRecord{SourcePath: copyPath, SourceType: SourceTypePhoto})
	if err != nil || result.Duplicate || fake.addCalls != 1 {
		t.Fatalf("deleted item should no longer block import: %+v, %v, adds=%d", result, err, fake.addCalls)
	}
}

func TestEagleHashIndexFailsClosedWhenRefreshFails(t *testing.T) {
	fake := newFakeEagle(t)
	fake.broken = true
	idx := newTestIndex(t, fake)
	path := writeTestImage(t, "new.png", []byte("new image"))
	if _, err := idx.Import(PhotoRecord{SourcePath: path}); err == nil {
		t.Fatal("expected error on index refresh failure")
	}
	if fake.addCalls != 0 {
		t.Fatal("Eagle add must never happen without a trusted index")
	}
}

func TestEagleHashIndexRetriesOnPaginationDrift(t *testing.T) {
	fake := newFakeEagle(t)
	fake.addOriginal(t, "ITEM1", "one.png", []byte("img1"))
	fake.addOriginal(t, "ITEM2", "two.png", []byte("img2"))
	fake.addOriginal(t, "ITEM3", "three.png", []byte("img3"))
	fake.maxPageSize = 2

	// Simulate an item inserted at the front between page 0 and page 1 on the
	// first attempt, which pushes ITEM2 onto page 1 (duplicate) and leaves the
	// newly inserted item unseen until the retry.
	inserted := false
	fake.onV2Get = func(f *fakeEagle, offset, limit int) ([]eagleListItem, int, bool) {
		if offset == 2 && !inserted {
			inserted = true
			itemDir := filepath.Join(f.library, "images", "ITEM0.info")
			if err := os.MkdirAll(itemDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(itemDir, "zero.png"), []byte("img0"), 0600); err != nil {
				t.Fatal(err)
			}
			f.items = append([]eagleListItem{{ID: "ITEM0", Name: "zero", Ext: "png"}}, f.items...)
		}
		return nil, 0, false
	}

	idx := newTestIndex(t, fake)
	copyPath := writeTestImage(t, "dup.png", []byte("img0"))
	result, err := idx.Import(PhotoRecord{SourcePath: copyPath, SourceType: SourceTypePhoto})
	if err != nil {
		t.Fatalf("expected retry to recover from pagination drift, got error: %v", err)
	}
	if !result.Duplicate || result.ItemID != "ITEM0" || fake.addCalls != 0 {
		t.Fatalf("expected newly inserted item to be detected as duplicate after retry: %+v, adds=%d", result, fake.addCalls)
	}
}

func TestEagleHashIndexFallsBackToV1WhenV2PaginationStaysUnstable(t *testing.T) {
	fake := newFakeEagle(t)
	fake.addOriginal(t, "ITEM1", "one.png", []byte("img1"))
	fake.addOriginal(t, "ITEM2", "two.png", []byte("img2"))
	fake.addOriginal(t, "ITEM3", "three.png", []byte("img3"))
	fake.maxPageSize = 2
	fake.enableV1List = true

	// Always return a duplicate across the page boundary on v2 so all retries drift.
	fake.onV2Get = func(f *fakeEagle, offset, limit int) ([]eagleListItem, int, bool) {
		if limit == 1 {
			return f.items[:1], len(f.items), true
		}
		if offset == 0 {
			return []eagleListItem{f.items[0], f.items[1]}, len(f.items), true
		}
		return []eagleListItem{f.items[1]}, len(f.items), true
	}

	idx := newTestIndex(t, fake)
	copyPath := writeTestImage(t, "dup3.png", []byte("img3"))
	result, err := idx.Import(PhotoRecord{SourcePath: copyPath, SourceType: SourceTypePhoto})
	if err != nil {
		t.Fatalf("expected v1 fallback to succeed, got error: %v", err)
	}
	if fake.v1Calls == 0 {
		t.Fatal("expected v1 /api/item/list fallback to be called")
	}
	if !result.Duplicate || result.ItemID != "ITEM3" || fake.addCalls != 0 {
		t.Fatalf("expected ITEM3 duplicate detected via v1 fallback: %+v, adds=%d", result, fake.addCalls)
	}
}

func TestEagleHashIndexFailsClosedWhenDriftPersistsWithoutV1Fallback(t *testing.T) {
	fake := newFakeEagle(t)
	fake.addOriginal(t, "ITEM1", "one.png", []byte("img1"))
	fake.addOriginal(t, "ITEM2", "two.png", []byte("img2"))
	fake.addOriginal(t, "ITEM3", "three.png", []byte("img3"))
	fake.maxPageSize = 2
	fake.enableV1List = false

	fake.onV2Get = func(f *fakeEagle, offset, limit int) ([]eagleListItem, int, bool) {
		if offset == 0 {
			return []eagleListItem{f.items[0], f.items[1]}, len(f.items), true
		}
		return []eagleListItem{f.items[1]}, len(f.items), true
	}

	idx := newTestIndex(t, fake)
	path := writeTestImage(t, "new.png", []byte("brand new"))
	if _, err := idx.Import(PhotoRecord{SourcePath: path, SourceType: SourceTypePhoto}); err == nil {
		t.Fatal("expected error when v2 pagination keeps drifting and v1 fallback is unavailable")
	}
	if fake.addCalls != 0 {
		t.Fatal("Eagle add must never happen when item listing is incomplete")
	}
}

func TestEagleHashIndexFailsClosedOnEmptyItemID(t *testing.T) {
	fake := newFakeEagle(t)
	fake.items = append(fake.items, eagleListItem{ID: "", Name: "broken", Ext: "png"})
	idx := newTestIndex(t, fake)
	path := writeTestImage(t, "new.png", []byte("brand new"))
	if _, err := idx.Import(PhotoRecord{SourcePath: path, SourceType: SourceTypePhoto}); err == nil {
		t.Fatal("expected error on empty item ID")
	}
	if fake.addCalls != 0 {
		t.Fatal("Eagle add must never happen on empty item ID")
	}
}
