package postgres

import "github.com/StuHelper/stuhelper-resources"

func (t *transaction) UploadPolicy() (resources.UploadPolicy, error) {
	return read[resources.UploadPolicy](t, `SELECT data FROM resources.upload_policy_revisions ORDER BY revision DESC LIMIT 1`)
}

func (t *transaction) SaveUploadPolicy(policy resources.UploadPolicy) error {
	return t.save(`INSERT INTO resources.upload_policy_revisions(revision,data) VALUES($1,$2)`, policy, policy.Revision)
}
