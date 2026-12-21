package metrics

import (
	"database/sql"
	"errors"
	"time"
)

// The reads of the alert pass (#34). Each takes its window from the caller,
// never from the store's Now: the pass judges metrics.db as it is at the
// moment it is given, while the gateway's writes keep using Now.

// MinuteMean is a host's CPU over one minute of its 10 s samples.
type MinuteMean struct {
	// Minute is when the minute starts.
	Minute time.Time
	// Mean is the mean of the minute's samples, in percent of all the
	// host's cores.
	Mean float64
	// N is how many samples the minute has: six when none was missed.
	N int
}

// HostCPUMinutes returns the mean of a host's CPU for each minute of its 10 s
// samples with from <= ts < to, the oldest first. A minute without a sample
// is left out. Whole minutes for from and to give whole minutes.
func (s *Store) HostCPUMinutes(hostID string, from, to time.Time) ([]MinuteMean, error) {
	rows, err := s.db.Query(`SELECT ts / 60 * 60, AVG(cpu), COUNT(cpu)
		FROM samples
		WHERE series = (SELECT id FROM series WHERE host = ? AND kind = ? AND name = '')
			AND res = ? AND ts >= ? AND ts < ? AND cpu IS NOT NULL
		GROUP BY ts / 60
		ORDER BY ts / 60`, hostID, kindHost, Res10s, unixCeil(from), unixCeil(to))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	minutes := []MinuteMean{}
	for rows.Next() {
		var (
			minute int64
			mean   float64
			n      int
		)
		if err := rows.Scan(&minute, &mean, &n); err != nil {
			return nil, err
		}
		minutes = append(minutes, MinuteMean{Minute: time.Unix(minute, 0).UTC(), Mean: mean / hundredths, N: n})
	}

	return minutes, rows.Err()
}

// MountStat is the usage of one of a host's mounts over a window, in percent
// of its size: used / total, as the UI's bars show it.
type MountStat struct {
	Mount  string
	Device string
	// N is how many samples of the mount the window has.
	N int
	// MinPct and MaxPct are the lowest and the highest usage in the window,
	// LastPct the newest.
	MinPct  float64
	MaxPct  float64
	LastPct float64
	// LastAt is when the newest sample was taken.
	LastAt time.Time
}

// MountStats returns the usage of each mount a host reported in its 10 s
// samples with from <= ts <= to, by mount point. A mount without a sample in
// the window, or whose size is unknown, is left out.
func (s *Store) MountStats(hostID string, from, to time.Time) ([]MountStat, error) {
	rows, err := s.db.Query(`SELECT series.name, series.device, samples.ts, samples.disk, samples.disk_total
		FROM series
		JOIN samples ON samples.series = series.id AND samples.res = ?
		WHERE series.host = ? AND series.kind = ? AND samples.ts >= ? AND samples.ts <= ?
			AND samples.disk IS NOT NULL AND samples.disk_total > 0
		ORDER BY series.name, samples.ts`, Res10s, hostID, kindMount, unixCeil(from), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	stats := []MountStat{}
	for rows.Next() {
		var (
			name, device string
			ts           int64
			used, total  int64
		)
		if err := rows.Scan(&name, &device, &ts, &used, &total); err != nil {
			return nil, err
		}
		usage := float64(used) / float64(total) * 100

		// the rows come by mount, then by time
		if len(stats) == 0 || stats[len(stats)-1].Mount != name {
			stats = append(stats, MountStat{Mount: name, Device: device, MinPct: usage, MaxPct: usage})
		}
		stat := &stats[len(stats)-1]
		stat.N++
		stat.MinPct = min(stat.MinPct, usage)
		stat.MaxPct = max(stat.MaxPct, usage)
		stat.LastPct = usage
		stat.LastAt = time.Unix(ts, 0).UTC()
	}

	return stats, rows.Err()
}

// TopContainer returns the Docker id of a host's container with the highest
// mean CPU in its 10 s samples with from <= ts <= to, or "" when no container
// used any. A container's CPU is on the scale of docker stats, where one core
// is 100 %, so only the order of containers says something next to the
// host's.
func (s *Store) TopContainer(hostID string, from, to time.Time) (string, error) {
	var id string
	err := s.db.QueryRow(`SELECT series.name
		FROM series
		JOIN samples ON samples.series = series.id AND samples.res = ?
		WHERE series.host = ? AND series.kind = ? AND samples.ts >= ? AND samples.ts <= ? AND samples.cpu IS NOT NULL
		GROUP BY series.id
		HAVING AVG(samples.cpu) > 0
		ORDER BY AVG(samples.cpu) DESC, series.name
		LIMIT 1`, Res10s, hostID, kindContainer, unixCeil(from), to.Unix()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// RestartsSince adds up the restart ledger of a host's containers, by
// container name, over the notes with from <= ts <= to. A container that did
// not restart in the window is left out.
func (s *Store) RestartsSince(hostID string, from, to time.Time) (map[string]int, error) {
	rows, err := s.db.Query(`SELECT name, SUM(count) FROM restarts WHERE host = ? AND ts >= ? AND ts <= ? GROUP BY name`,
		hostID, unixCeil(from), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	restarts := map[string]int{}
	for rows.Next() {
		var (
			name  string
			count int
		)
		if err := rows.Scan(&name, &count); err != nil {
			return nil, err
		}
		if count > 0 {
			restarts[name] = count
		}
	}

	return restarts, rows.Err()
}

// unixCeil is t in Unix seconds, rounded up: the first whole second at or
// after t, as samples and notes are stamped in whole seconds.
func unixCeil(t time.Time) int64 {
	seconds := t.Unix()
	if t.Nanosecond() > 0 {
		seconds++
	}
	return seconds
}
