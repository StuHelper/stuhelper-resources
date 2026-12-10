package postgres

import (
	"encoding/json"

	"github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

func (t *transaction) UploadPolicy() (resources.UploadPolicy, error) {
	raw, err := t.q.GetUploadPolicy(t.ctx)
	return decodeOne[resources.UploadPolicy](raw, err)
}

func (t *transaction) SaveUploadPolicy(policy resources.UploadPolicy) error {
	data, err := json.Marshal(policy)
	if err != nil {
		return resources.ErrInput
	}
	return safe(t.q.InsertUploadPolicy(t.ctx, db.InsertUploadPolicyParams{
		Revision: policy.Revision,
		Column2:  data,
	}))
}
