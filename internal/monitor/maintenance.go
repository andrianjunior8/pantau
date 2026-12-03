package monitor

import (
	"context"
	"time"

	"github.com/andrianjunior8/pantau/internal/maintenance"
	"github.com/andrianjunior8/pantau/internal/notify"
)

// maintenancePoll is how often the watcher looks for windows that started or
// ended. Announcements are at most this late.
const maintenancePoll = 10 * time.Second

// WatchMaintenance tells each window's notifiers when it starts and ends,
// until ctx is done. A window already running when the watcher starts is not
// announced as started, so restarting pantau mid-window sends no duplicate;
// its end is still announced.
//
// Run it before Close and stop it first: Close shuts the outboxes it uses.
func (s *Service) WatchMaintenance(ctx context.Context) {
	running := s.maint.Running(s.now())
	ticker := time.NewTicker(maintenancePoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			running = s.announceMaintenance(running, s.now())
		}
	}
}

// announceMaintenance notifies about windows that ended or started since
// prev was taken, and returns the windows running at now.
func (s *Service) announceMaintenance(prev []maintenance.Occurrence, now time.Time) []maintenance.Occurrence {
	cur := s.maint.Running(now)
	for _, o := range without(prev, cur) {
		s.announce(o, notify.KindMaintenanceEnded, now)
	}
	for _, o := range without(cur, prev) {
		s.announce(o, notify.KindMaintenanceStarted, now)
	}
	return cur
}

// without returns the occurrences of a that are not in b.
func without(a, b []maintenance.Occurrence) []maintenance.Occurrence {
	inB := make(map[maintenance.Key]bool, len(b))
	for _, o := range b {
		inB[o.Key()] = true
	}
	var out []maintenance.Occurrence
	for _, o := range a {
		if !inB[o.Key()] {
			out = append(out, o)
		}
	}
	return out
}

func (s *Service) announce(o maintenance.Occurrence, kind string, now time.Time) {
	s.log.Info("maintenance window", "event", kind, "window", o.Name, "end", o.End)
	if len(o.Notify) == 0 {
		return
	}
	s.notify(notify.MaintenanceEvent{
		Kind:     kind,
		Window:   o.Name,
		Monitors: s.monitorNames(o.Monitors),
		Start:    o.Start,
		End:      o.End,
		At:       now,
	}, o.Notify)
}

// monitorNames maps monitor IDs to display names. The status page and
// alerts show names; IDs are a config detail.
func (s *Service) monitorNames(ids []string) []string {
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		if m := s.byID[id]; m != nil {
			names = append(names, m.cfg.Name)
		}
	}
	return names
}
