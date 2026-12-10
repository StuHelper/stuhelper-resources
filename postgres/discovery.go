package postgres

import (
	"encoding/json"
	"fmt"

	m "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

func (t *transaction) writeDiscovery(d m.DiscoveryDocument) error {
	if d.Revision < 1 || d.At.IsZero() {
		return m.ErrInput
	}
	if !d.Visible {
		d.Title = ""
		d.CourseID = ""
		d.TeacherIDs = nil
	}
	data, err := json.Marshal(d)
	if err != nil {
		return m.ErrInput
	}
	if err = t.q.InsertDiscoveryHistory(t.ctx, db.InsertDiscoveryHistoryParams{
		ID:       d.Target.ID,
		Revision: d.Revision,
		Column3:  data,
	}); err != nil {
		return safe(err)
	}
	return t.saveEnvelope(m.Envelope{
		SpecVersion: "1.0",
		ID:          fmt.Sprintf("discovery:%s:%d", d.Target.ID, d.Revision),
		Source:      "resources",
		Type:        "resources.discovery.v1",
		Subject:     d.Target.ID,
		Time:        d.At,
		Data:        data,
	})
}

// Only the active published version can supply public metadata. A pending
// replacement never contributes its proposed title or associations.
func (t *transaction) saveDiscovery(r m.Record) error {
	d := m.DiscoveryDocument{
		Target:   m.DiscoveryTarget{Source: "resources", ID: r.ID, Kind: "resource"},
		Revision: r.Revision,
		SchoolID: r.SchoolID,
	}
	ts, err := t.q.TransactionTimestamp(t.ctx)
	if err != nil {
		return safe(err)
	}
	d.At = ts.Time
	if r.State == "published" && r.ActiveID != "" {
		v, err := t.Version(r.ActiveID)
		if err != nil {
			return err
		}
		d.Visible = v.Version.State == "published" && v.ReferenceID != ""
		d.Title = v.Version.Metadata.Title
		d.CourseID = v.Version.Metadata.Associations.CourseID
		if v.Version.Metadata.Associations.TeacherID != "" {
			d.TeacherIDs = []string{v.Version.Metadata.Associations.TeacherID}
		}
	}
	return t.writeDiscovery(d)
}

func (t *transaction) DiscoveryCurrent(ids []string) ([]m.DiscoveryDocument, error) {
	rows, err := t.q.DiscoveryCurrent(t.ctx, ids)
	return decodeMany[m.DiscoveryDocument](rows, err)
}
