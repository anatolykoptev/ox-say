package daemon

import (
	"errors"
	"net/http"
	"time"

	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// rosterWriteGrace is how long after finish the app may deliver the last read
// of the call window. It only widens the data input; recording is never touched.
const rosterWriteGrace = time.Minute

// handleMeetingRoster stores one observation of the call window and answers
// the names the daemon can derive from the roster so far. Errors here are only
// for the posting client: nothing in this handler changes recording state.
func (d *Daemon) handleMeetingRoster(w http.ResponseWriter, r *http.Request) {
	var obs meeting.Observation
	if err := decodeStrict(r, &obs); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id := r.PathValue("id")
	m, err := d.Meet.Store.Load(id)
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	now := time.Now()
	if !rosterWindowOpen(*m, now) {
		writeErr(w, http.StatusConflict, "roster observations are accepted only while recording or within a minute after finishing")
		return
	}
	dir, err := d.Meet.Store.Dir(id)
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	elapsed := now.Sub(m.Started).Seconds()
	if elapsed < 0 {
		elapsed = 0
	}

	d.rosterMu.Lock()
	defer d.rosterMu.Unlock()
	roster := meeting.LoadRoster(dir)
	if err := roster.Merge(obs, elapsed); err != nil {
		if errors.Is(err, meeting.ErrRoster) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		d.writeMeetingErr(w, err)
		return
	}
	roster.Decision = meeting.DecideAuto(roster, m.Labels.Me)
	if err := meeting.SaveRoster(dir, roster); err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"auto_names": meeting.AutoNames(roster.Decision)})
}

// rosterWindowOpen reports whether a roster observation may still be accepted:
// any time during recording, or briefly after finish for the final read in flight.
func rosterWindowOpen(m meeting.Manifest, now time.Time) bool {
	if m.Status == meeting.StatusRecording {
		return true
	}
	return m.Ended != nil && !now.Before(*m.Ended) && now.Sub(*m.Ended) <= rosterWriteGrace
}

// autoNamesForMeeting re-runs the one Go decider for the meeting GET view.
func autoNamesForMeeting(dir, meLabel string) map[string]string {
	names := meeting.AutoNames(meeting.DecideAuto(meeting.LoadRoster(dir), meLabel))
	if len(names) == 0 {
		return nil
	}
	return names
}
