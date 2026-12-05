package postgres

import "github.com/StuHelper/stuhelper-resources"

func (t *transaction) UploadPurpose(school, access string) (resources.UploadPurposeUpdate, error) {
	return read[resources.UploadPurposeUpdate](t, `SELECT data FROM resources.upload_purpose_revisions
		WHERE school_id=$1 AND access=$2 ORDER BY revision DESC LIMIT 1`, school, access)
}

func (t *transaction) SaveUploadPurpose(school, access string, value resources.UploadPurposeUpdate) error {
	return t.save(`INSERT INTO resources.upload_purpose_revisions(school_id,access,revision,data)
		VALUES($1,$2,$3,$4)`, value, school, access, value.Revision)
}
