package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/SeriousBug/Veery/internal/api"
)

const testStatusKey = "a-status-key-for-tests"

func statusHash(t *testing.T) []byte {
	t.Helper()
	sum := sha256.Sum256([]byte(testStatusKey))
	h, err := ParseStatusKeyHash(hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func getWithKey(t *testing.T, client *http.Client, url, authorization string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

func TestStatusIsOffWithoutAKey(t *testing.T) {
	ts, _, client, srv := testServerWith(t)
	srv.SetLatestMetrics(api.MetricsSnapshot{At: 1})
	for _, authz := range []string{"", "Bearer ", "Bearer " + testStatusKey} {
		if code, body := getWithKey(t, client, ts.URL+"/api/status", authz); code != http.StatusNotFound {
			t.Errorf("%q: status %d, want 404: %s", authz, code, body)
		}
	}
}

func TestStatusNeedsTheRightKey(t *testing.T) {
	ts, _, client, srv := testServerWith(t)
	srv.cfg.StatusKeyHash = statusHash(t)
	srv.SetLatestMetrics(api.MetricsSnapshot{At: 1})
	hash := hex.EncodeToString(srv.cfg.StatusKeyHash)
	for _, authz := range []string{"", testStatusKey, "Bearer ", "Bearer wrong", "Bearer " + hash} {
		if code, _ := getWithKey(t, client, ts.URL+"/api/status", authz); code != http.StatusUnauthorized {
			t.Errorf("%q: status %d, want 401", authz, code)
		}
	}
}

func TestStatusReport(t *testing.T) {
	ts, _, client, srv := testServerWith(t)
	srv.cfg.StatusKeyHash = statusHash(t)
	authz := "Bearer " + testStatusKey

	if code, _ := getWithKey(t, client, ts.URL+"/api/status", authz); code != http.StatusServiceUnavailable {
		t.Fatalf("before the first sample: status %d, want 503", code)
	}

	srv.SetLatestMetrics(api.MetricsSnapshot{At: 1700000000, Host: api.HostMetrics{
		CPUPercent: 12.5, MemUsed: 3, MemTotal: 4,
		Disks: []api.DiskUsage{{Key: "k", Mount: "/array", Used: 5, Total: 6}},
		Mdadm: []api.MdArray{{Name: "md0", State: api.MdDegraded, DevicesUp: 3, DevicesTotal: 4, SyncAction: "idle"}},
	}})
	code, body := getWithKey(t, client, ts.URL+"/api/status", authz)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	var got StatusReport
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	want := StatusReport{
		At: 1700000000, CPUPercent: 12.5, MemUsed: 3, MemTotal: 4,
		Disks:    []StatusDisk{{Mount: "/array", Used: 5, Total: 6}},
		Raid:     []StatusRaid{{Name: "md0", State: api.MdDegraded, DevicesUp: 3, DevicesTotal: 4, SyncAction: "idle"}},
		Services: []StatusService{},
		// The test server has no Docker, which must not look like an empty host.
		ServicesKnown: false,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestStatusListsServices(t *testing.T) {
	rep := buildStatus(api.MetricsSnapshot{}, []api.Stack{{ID: "media", Name: "media", Containers: []api.Container{
		{ID: "1", Name: "plex", Image: "private/image", Status: api.StatusRunning},
		{ID: "2", Name: "sonarr", Status: api.StatusStopped},
	}}})
	want := []StatusService{
		{Name: "plex", Stack: "media", Status: api.StatusRunning},
		{Name: "sonarr", Stack: "media", Status: api.StatusStopped},
	}
	if !reflect.DeepEqual(rep.Services, want) {
		t.Fatalf("got %+v, want %+v", rep.Services, want)
	}
}

// The key reads one report. It must not work as a login anywhere else.
func TestStatusKeyOpensNothingElse(t *testing.T) {
	ts, _, client, srv := testServerWith(t)
	srv.cfg.StatusKeyHash = statusHash(t)
	authz := "Bearer " + testStatusKey
	for _, path := range []string{"/api/stacks", "/api/settings", "/api/users", "/api/events", "/auth/me"} {
		if code, _ := getWithKey(t, client, ts.URL+path, authz); code != http.StatusUnauthorized {
			t.Errorf("GET %s with the status key: status %d, want 401", path, code)
		}
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/containers/x/stop", strings.NewReader("{}"))
	req.Header.Set("Authorization", authz)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("stopping a container with the status key: status %d, want 401", resp.StatusCode)
	}
}

func TestParseStatusKeyHash(t *testing.T) {
	if h, err := ParseStatusKeyHash("  "); h != nil || err != nil {
		t.Errorf("empty: got %v, %v", h, err)
	}
	for _, bad := range []string{"not hex", "abcd", testStatusKey} {
		if _, err := ParseStatusKeyHash(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
