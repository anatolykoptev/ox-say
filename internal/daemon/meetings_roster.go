package daemon

import (
	"errors"
	"net/http"
	"time"

	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// handleMeetingRoster stores one observation of the call window and answers
// the names the effective speaker state derives from the roster so far. Errors
// here are only for the posting client: nothing in this handler changes
// recording state. The status check and the write share rosterMu, so the
// roster freezes when the recording ends.
func (d *Daemon) handleMeetingRoster(w http.ResponseWriter, r *http.Request) {
	var obs meeting.Observation
	if err := decodeStrict(r, &obs); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	id := r.PathValue("id")
	dir, err := d.Meet.Store.Dir(id)
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}

	d.rosterMu.Lock()
	defer d.rosterMu.Unlock()
	m, err := d.Meet.Store.Load(id)
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	if m.Status != meeting.StatusRecording {
		writeErr(w, http.StatusConflict, "roster observations are accepted only while recording")
		return
	}
	elapsed := time.Since(m.Started).Seconds()
	if elapsed < 0 {
		elapsed = 0
	}
	// The answer must apply user-name precedence; when that state is unreadable,
	// refuse before the observation is committed.
	if _, err := meeting.LoadSpeakers(dir); err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	roster := meeting.LoadRoster(dir)
	if err := roster.Merge(obs, elapsed, m.Labels.Me); err != nil {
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
	st, err := meeting.LoadSpeakers(dir) // the one overlay, now over the just-written roster
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"auto_names": meeting.AutoNames(st)})
}

// autoNamesForMeeting reads the effective speaker state for the meeting GET view.
func autoNamesForMeeting(dir string) map[string]string {
	st, err := meeting.LoadSpeakers(dir)
	if err != nil {
		return nil
	}
	names := meeting.AutoNames(st)
	if len(names) == 0 {
		return nil
	}
	return names
}
