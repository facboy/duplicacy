// Copyright (c) Acrosync LLC. All rights reserved.
// Free for personal use and commercial trial
// Commercial use requires per-user licenses available from https://duplicacy.com

package duplicacy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestB2ListFileNamesDelimiterStartFileName verifies that delimiter-scoped listings align startFileName with prefix,
// which b2_list_file_names requires when both parameters are sent.
func TestB2ListFileNamesDelimiterStartFileName(t *testing.T) {

	setTestingT(t)
	defer recovering(t)

	var gotPrefix, gotStart, gotDelimiter string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("Failed to decode request body: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		gotPrefix, _ = body["prefix"].(string)
		gotStart, _ = body["startFileName"].(string)
		gotDelimiter, _ = body["delimiter"].(string)

		if gotPrefix != "" && !strings.HasPrefix(gotStart, gotPrefix) {
			http.Error(w, "startFileName must start with prefix", http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"files":[{"action":"folder","fileName":"backup/snapshots/host1/"}]}`))
	}))
	defer server.Close()

	client := &B2Client{
		HTTPClient:         server.Client(),
		BucketID:           "bucket-1",
		StorageDir:         "backup/",
		APIURL:             server.URL,
		AuthorizationToken: "token",
	}

	entries, err := client.ListFileNames(0, "snapshots", false, false, "/")
	if err != nil {
		t.Fatalf("ListFileNames failed: %v", err)
	}
	if gotPrefix != "backup/snapshots/" {
		t.Errorf("Expecting prefix %q, got %q", "backup/snapshots/", gotPrefix)
	}
	if gotDelimiter != "/" {
		t.Errorf("Expecting delimiter %q, got %q", "/", gotDelimiter)
	}
	if !strings.HasPrefix(gotStart, gotPrefix) {
		t.Errorf("Expecting startFileName %q to start with prefix %q", gotStart, gotPrefix)
	}
	if len(entries) != 1 || entries[0].FileName != "snapshots/host1/" {
		t.Errorf("Unexpected entries: %+v", entries)
	}
}
