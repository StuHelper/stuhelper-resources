package postgres

import (
	"encoding/json"

	"github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

func (t *transaction) UploadPurpose(school, access string) (resources.UploadPurposeUpdate, error) {
	raw, err := t.q.GetUploadPurpose(t.ctx, db.GetUploadPurposeParams{
		SchoolID: school,
		Access:   access,
	})
	return decodeOne[resources.UploadPurposeUpdate](raw, err)
}

func (t *transaction) SaveUploadPurpose(school, access string, value resources.UploadPurposeUpdate) error {
	data, err := json.Marshal(value)
	if err != nil {
		return resources.ErrInput
	}
	return safe(t.q.InsertUploadPurpose(t.ctx, db.InsertUploadPurposeParams{
		SchoolID: school,
		Access:   access,
		Revision: value.Revision,
		Column4:  data,
	}))
}
