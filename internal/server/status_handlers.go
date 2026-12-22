package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/SeriousBug/Veery/internal/api"
)

// StatusReport is what GET /api/status answers: enough to tell whether the host
// is well, and nothing that identifies a user or lets the caller change
// anything. It lives here and not in internal/api because the web UI does not
// use it.
type StatusReport struct {
	// At is the Unix time the host numbers were sampled.
	At         int64           `json:"at"`
	CPUPercent float64         `json:"cpuPercent"`
	MemUsed    uint64          `json:"memUsed"`
	MemTotal   uint64          `json:"memTotal"`
	Disks      []StatusDisk    `json:"disks"`
	Raid       []StatusRaid    `json:"raid"`
	Services   []StatusService `json:"services"`
	// ServicesKnown is false when Docker did not answer, so a caller does not
	// read an empty list as "nothing is running".
	ServicesKnown bool `json:"servicesKnown"`
}

// StatusDisk is the capacity of one filesystem the UI shows.
type StatusDisk struct {
	Mount string `json:"mount"`
	Used  uint64 `json:"used"`
	Total uint64 `json:"total"`
}

// StatusRaid is the health of one mdadm array.
type StatusRaid struct {
	Name         string           `json:"name"`
	State        api.MdArrayState `json:"state"`
	DevicesUp    int              `json:"devicesUp"`
	DevicesTotal int              `json:"devicesTotal"`
	SyncAction   api.MdSyncAction `json:"syncAction"`
	SyncPercent  float64          `json:"syncPercent"`
}

// StatusService is one container and whether it is up.
type StatusService struct {
	Name   string              `json:"name"`
	Stack  string              `json:"stack"`
	Status api.ContainerStatus `json:"status"`
}

// ParseStatusKeyHash checks a VEERY_STATUS_KEY_SHA256 value. Empty is valid and
// leaves the status endpoint off.
func ParseStatusKeyHash(v string) ([]byte, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, nil
	}
	sum, err := hex.DecodeString(v)
	if err != nil || len(sum) != sha256.Size {
		return nil, fmt.Errorf("want the SHA-256 of the key as %d hex characters", sha256.Size*2)
	}
	return sum, nil
}

// SetLatestMetrics records the newest snapshot for the status endpoint.
func (s *Server) SetLatestMetrics(snap api.MetricsSnapshot) { s.latest.Store(&snap) }

// requireStatusKey gates a handler behind the status key. The key only opens
// the routes wrapped in this, so it cannot stand in for a signed-in session.
func (s *Server) requireStatusKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(s.cfg.StatusKeyHash) == 0 {
			writeErr(w, http.StatusNotFound, "status endpoint is not enabled")
			return
		}
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		sum := sha256.Sum256([]byte(key))
		if !ok || subtle.ConstantTimeCompare(sum[:], s.cfg.StatusKeyHash) != 1 {
			writeErr(w, http.StatusUnauthorized, "wrong status key")
			return
		}
		next(w, r)
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	snap := s.latest.Load()
	if snap == nil {
		writeErr(w, http.StatusServiceUnavailable, "no metrics yet")
		return
	}
	var stacks []api.Stack
	known := false
	if s.dkr != nil {
		var err error
		if stacks, err = s.dkr.ListStacks(r.Context()); err != nil {
			log.Printf("status: list stacks: %v", err)
		} else {
			known = true
		}
	}
	rep := buildStatus(*snap, stacks)
	rep.ServicesKnown = known
	writeJSON(w, http.StatusOK, rep)
}

func buildStatus(snap api.MetricsSnapshot, stacks []api.Stack) StatusReport {
	h := snap.Host
	rep := StatusReport{
		At:         snap.At,
		CPUPercent: h.CPUPercent,
		MemUsed:    h.MemUsed,
		MemTotal:   h.MemTotal,
		Disks:      []StatusDisk{},
		Raid:       []StatusRaid{},
		Services:   []StatusService{},
	}
	for _, d := range h.Disks {
		rep.Disks = append(rep.Disks, StatusDisk{Mount: d.Mount, Used: d.Used, Total: d.Total})
	}
	for _, a := range h.Mdadm {
		rep.Raid = append(rep.Raid, StatusRaid{
			Name:         a.Name,
			State:        a.State,
			DevicesUp:    a.DevicesUp,
			DevicesTotal: a.DevicesTotal,
			SyncAction:   a.SyncAction,
			SyncPercent:  a.SyncPercent,
		})
	}
	for _, st := range stacks {
		for _, c := range st.Containers {
			rep.Services = append(rep.Services, StatusService{Name: c.Name, Stack: st.Name, Status: c.Status})
		}
	}
	return rep
}
