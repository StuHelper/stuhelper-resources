package postgres

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/StuHelper/stuhelper-platform/outbox"
	m "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

var inboxUUIDPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func deterministicInboxEventUUID(id string) string {
	if inboxUUIDPattern.MatchString(id) {
		return id
	}
	sum := md5.Sum([]byte("resources.inbox:" + id))
	hexStr := hex.EncodeToString(sum[:])
	return hexStr[0:8] + "-" + hexStr[8:12] + "-5" + hexStr[13:16] + "-8" + hexStr[17:20] + "-" + hexStr[20:32]
}

func (t *transaction) Coverage(id string) (m.Coverage, error) {
	raw, err := t.q.GetCoverage(t.ctx, id)
	return decodeOne[m.Coverage](raw, err)
}

func (t *transaction) Coverages(limit int, after string) ([]m.Coverage, error) {
	rows, err := t.q.ListCoverages(t.ctx, db.ListCoveragesParams{
		Column1: after,
		Limit:   int32(limit),
	})
	return decodeMany[m.Coverage](rows, err)
}

func (t *transaction) SaveCoverage(v m.Coverage) error {
	data, err := json.Marshal(v)
	if err != nil {
		return m.ErrInput
	}
	return safe(t.q.UpsertCoverage(t.ctx, db.UpsertCoverageParams{
		ID:      v.PlanID,
		Column2: data,
	}))
}

func (t *transaction) Purchase(id string) (m.PurchaseSource, error) {
	raw, err := t.q.GetPurchase(t.ctx, id)
	return decodeOne[m.PurchaseSource](raw, err)
}

func (t *transaction) SavePurchase(v m.PurchaseSource) error {
	data, err := json.Marshal(v)
	if err != nil {
		return m.ErrInput
	}
	return safe(t.q.UpsertPurchase(t.ctx, db.UpsertPurchaseParams{
		ID:         v.OrderID,
		OwnerKey:   v.Owner.Key(),
		ResourceID: v.ResourceID,
		Column4:    data,
	}))
}

func (t *transaction) Membership(owner, plan string) (m.Membership, error) {
	raw, err := t.q.GetMembership(t.ctx, db.GetMembershipParams{
		OwnerKey: owner,
		PlanID:   plan,
	})
	return decodeOne[m.Membership](raw, err)
}

func (t *transaction) SaveMembership(v m.Membership) error {
	data, err := json.Marshal(v)
	if err != nil {
		return m.ErrInput
	}
	return safe(t.q.UpsertMembership(t.ctx, db.UpsertMembershipParams{
		OwnerKey: v.Owner.Key(),
		PlanID:   v.PlanID,
		Column3:  data,
	}))
}

func (t *transaction) RecordInbox(eventID, aggregateKey string, revision int64) (bool, bool, error) {
	if eventID == "" || aggregateKey == "" || revision < 1 {
		return false, false, m.ErrInput
	}
	dup, err := t.repo.Outbox().RecordInbox(t.ctx, t.tx, deterministicInboxEventUUID(eventID), aggregateKey, revision)
	if errors.Is(err, outbox.ErrStaleRevision) {
		return false, true, nil
	}
	if err != nil {
		return false, false, safe(err)
	}
	return dup, false, nil
}

func (t *transaction) Envelope(v m.Envelope) error { return t.saveEnvelope(v) }

func (t *transaction) Rights(owner, id, school, directory, category string, now time.Time) (m.Entitlement, error) {
	row, err := t.q.CheckRights(t.ctx, db.CheckRightsParams{
		Column1: owner,
		Column2: id,
		Column3: school,
		Column4: directory,
		Column5: category,
		Column6: pgTime(now),
	})
	if err != nil {
		return m.Entitlement{}, safe(err)
	}
	return m.Entitlement{Purchased: row.Purchased, Member: row.Member}, nil
}

func (t *transaction) EntitledSchools(owner string, now time.Time) ([]string, error) {
	rows, err := t.q.EntitledSchools(t.ctx, db.EntitledSchoolsParams{
		Column1: owner,
		Column2: pgTime(now),
	})
	return rows, safe(err)
}
