package postgres

import (
	"encoding/json"
	"time"

	sq "github.com/Masterminds/squirrel"
	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres/internal/db"
)

var psql = sq.StatementBuilder.PlaceholderFormat(sq.Dollar)

func existsSubquery(b sq.SelectBuilder) sq.Sqlizer {
	return b.Prefix("EXISTS(").Suffix(")")
}

func parenSubquery(b sq.SelectBuilder) sq.Sqlizer {
	return b.Prefix("(").Suffix(")")
}

// resourceBrowseSelect builds the dynamic browse/count predicate using squirrel
// with question-mark placeholders so outer CTE builders can compose and bind
// every parameter in a single Dollar-formatted ToSql pass.
func resourceBrowseSelect(f r.Filter, columns ...string) sq.SelectBuilder {
	version := "r.active_id"
	if f.IncludeUnpublished {
		version = "COALESCE(NULLIF(r.proposal_id,''),r.active_id)"
	}
	sb := sq.Select(columns...).
		From("resources.records r").
		Join("resources.versions v ON v.id = " + version)

	if f.IncludeUnpublished {
		// No publication state restriction for unpublished views.
	} else if f.EntitledKey != "" {
		now := time.Now().UTC()
		if f.EntitledNow != nil {
			now = *f.EntitledNow
		}
		purchased := existsSubquery(
			sq.Select("1").
				From("resources.purchases p").
				Where(sq.Eq{"p.owner_key": f.EntitledKey}).
				Where("p.resource_id = r.id").
				Where("p.data->>'revoked' = 'false'"),
		)
		granted := existsSubquery(
			sq.Select("1").
				From("resources.grants g").
				Where(sq.Eq{"g.subject_key": f.EntitledKey}).
				Where("g.resource_id = r.id").
				Where("COALESCE(g.data->'Grant'->>'revoked', 'false') <> 'true'").
				Where(sq.Expr("(g.data->'Grant'->>'expires_at' IS NULL OR (g.data->'Grant'->>'expires_at')::timestamptz > ?)", now)),
		)
		sb = sb.Where("r.active_id <> ''").
			Where("v.data->'Version'->>'state' = 'published'").
			Where("COALESCE(v.data->>'ReferenceID', '') <> ''").
			Where(sq.Expr("r.school_id = ANY(?::text[])", f.AllowedSchools)).
			Where(sq.Or{
				sq.And{sq.Expr("r.state IN ('published','unlisted')"), purchased},
				sq.And{sq.Eq{"r.state": "published"}, granted},
			})
	} else {
		sb = sb.Where("r.state = 'published'").
			Where("v.data->'Version'->>'state' = 'published'")
	}

	if f.SchoolID != "" {
		sb = sb.Where(sq.Eq{"r.school_id": f.SchoolID})
	}
	if f.State != "" {
		sb = sb.Where(sq.Eq{"r.state": f.State})
	}
	if f.ProposalState != "" {
		proposalExists := existsSubquery(
			sq.Select("1").
				From("resources.versions pv").
				Where("pv.id = r.proposal_id").
				Where(sq.Expr("pv.data->'Version'->>'state' = ?", f.ProposalState)),
		)
		sb = sb.Where("r.proposal_id <> ''").Where(proposalExists)
	}
	if f.FailedOnly {
		failedExists := existsSubquery(
			sq.Select("1").
				From("resources.jobs j").
				Join("resources.versions pv ON pv.id = r.proposal_id").
				Where(sq.Eq{"j.state": "failed"}).
				Where("j.data->>'ResourceID' = r.id").
				Where("j.data->>'VersionID' = r.proposal_id").
				Where("j.data->>'Kind' = CASE pv.data->'Version'->>'state' WHEN 'pending' THEN 'review' WHEN 'preparing' THEN 'publish' END"),
		)
		sb = sb.Where("r.proposal_id <> ''").Where(failedExists)
	}
	if f.OwnerKey != "" {
		sb = sb.Where(sq.Eq{"r.owner_key": f.OwnerKey})
	}
	if f.CourseID != "" {
		ids := f.CourseIDs
		if len(ids) == 0 {
			ids = []string{f.CourseID}
		}
		sb = sb.Where(sq.Expr("v.data->'Version'->'metadata'->'associations'->>'course_id' = ANY(?::text[])", ids))
	}
	if f.CategoryID != "" {
		sb = sb.Where(sq.Expr("v.data->'Version'->'metadata'->>'category_id' = ?", f.CategoryID))
	}
	if f.DirectoryID != "" {
		sb = sb.Where(sq.Expr("v.data->'Version'->'metadata'->>'directory_id' = ?", f.DirectoryID))
	}
	if f.Access != "" {
		sb = sb.Where(sq.Expr("v.data->'Version'->'metadata'->>'access' = ?", f.Access))
	}
	if f.TeacherID != "" {
		sb = sb.Where(sq.Expr("v.data->'Version'->'metadata'->'associations'->>'teacher_id' = ?", f.TeacherID))
	}
	if f.TermID != "" {
		sb = sb.Where(sq.Expr("v.data->'Version'->'metadata'->'associations'->>'term_id' = ?", f.TermID))
	}
	if f.Tag != "" {
		sb = sb.Where(sq.Expr("COALESCE(v.data->'Version'->'metadata'->'tags', '[]'::jsonb) @> jsonb_build_array(?::text)", f.Tag))
	}
	if f.Query != "" {
		sb = sb.Where(sq.Expr(
			"(strpos(lower(v.data->'Version'->'metadata'->>'title'), lower(?)) > 0 OR strpos(lower(v.data->'Version'->'metadata'->>'description'), lower(?)) > 0)",
			f.Query, f.Query,
		))
	}
	if f.FileType != "" {
		fileMatch := existsSubquery(
			sq.Select("1").
				From("jsonb_array_elements(v.data->'Version'->'files') f").
				Where(sq.Expr(`lower(substring(f->>'filename' from '\.([^.]+)$')) = ?`, f.FileType)),
		)
		sb = sb.Where(sq.Or{
			sq.Expr(`lower(substring(v.data->'Version'->'file'->>'filename' from '\.([^.]+)$')) = ?`, f.FileType),
			fileMatch,
		})
	}
	if len(f.Attributes) > 0 {
		attrs, _ := json.Marshal(f.Attributes)
		sb = sb.Where(sq.Expr("COALESCE(v.data->'Version'->'metadata'->'attributes', '{}'::jsonb) @> ?::jsonb", string(attrs)))
	}
	return sb
}

func (t *transaction) Browse(f r.Filter) ([]r.Record, int64, error) {
	baseSQL, baseArgs, err := resourceBrowseSelect(f, "r.id", "(v.data->'Version'->>'created_at')::timestamptz AS at").ToSql()
	if err != nil {
		return nil, 0, r.ErrUnavailable
	}
	pageBuilder := sq.Select("id", "at").From("matched").Limit(uint64(f.Limit + 1))
	pageOrder := `page.id COLLATE "C"`
	if f.Sort == "newest" {
		pageBuilder = pageBuilder.
			Where(sq.Expr("(?::timestamptz IS NULL OR (at, id COLLATE \"C\") < (?::timestamptz, ?::text COLLATE \"C\"))", f.CursorTime, f.CursorTime, f.CursorID)).
			OrderBy("at DESC", `id COLLATE "C" DESC`)
		pageOrder = `page.at DESC, page.id COLLATE "C" DESC`
	} else {
		pageBuilder = pageBuilder.
			Where(sq.Expr(`id COLLATE "C" > ?`, f.After)).
			OrderBy(`id COLLATE "C"`)
	}
	pageSQL, pageArgs, err := pageBuilder.ToSql()
	if err != nil {
		return nil, 0, r.ErrUnavailable
	}
	cteArgs := make([]any, 0, len(baseArgs)+len(pageArgs))
	cteArgs = append(cteArgs, baseArgs...)
	cteArgs = append(cteArgs, pageArgs...)

	pageRecordsExpr := sq.Select("jsonb_agg(jsonb_build_object('record', rec.data, 'at', page.at) ORDER BY " + pageOrder + ")").
		From("page").
		Join("resources.records rec ON rec.id = page.id").
		Prefix("COALESCE((").
		Suffix("), '[]'::jsonb)")
	matchedCountExpr := parenSubquery(sq.Select("count(*)").From("matched"))

	query, args, err := psql.Select().
		Column(pageRecordsExpr).
		Column(matchedCountExpr).
		Prefix("WITH matched AS MATERIALIZED ("+baseSQL+"), page AS ("+pageSQL+")", cteArgs...).
		ToSql()
	if err != nil {
		return nil, 0, r.ErrUnavailable
	}

	var raw []byte
	var total int64
	if err := t.tx.QueryRow(t.ctx, query, args...).Scan(&raw, &total); err != nil {
		return nil, 0, safe(err)
	}
	var rows []struct {
		Record r.Record  `json:"record"`
		At     time.Time `json:"at"`
	}
	if json.Unmarshal(raw, &rows) != nil {
		return nil, 0, r.ErrUnavailable
	}
	out := make([]r.Record, 0, len(rows))
	for _, row := range rows {
		row.Record.BrowseAt = row.At
		out = append(out, row.Record)
	}
	return out, total, nil
}

func (t *transaction) ResourceCounts(f r.Filter, references map[string][]string) (r.ResourceCounts, error) {
	return t.ResourceCountsWithGroup(f, references, nil)
}

const maxResourceCountGroups = 100

func (t *transaction) ResourceCountsWithGroup(f r.Filter, references map[string][]string, groupField *r.Field) (r.ResourceCounts, error) {
	refs, err := json.Marshal(references)
	if err != nil {
		return r.ResourceCounts{}, r.ErrInput
	}

	cols := []string{"v.data->'Version'->'metadata'->'associations'->>'course_id' AS course_id"}
	var extraBaseArgs []any
	if groupField != nil {
		cols = append(cols, "v.data->'Version'->'metadata'->'attributes'->(?::text) AS group_attr")
		extraBaseArgs = append(extraBaseArgs, groupField.Key)
	}
	baseBuilder := resourceBrowseSelect(f, cols...)
	baseSQL, baseArgs, err := baseBuilder.ToSql()
	if err != nil {
		return r.ResourceCounts{}, r.ErrUnavailable
	}
	if len(extraBaseArgs) > 0 {
		baseArgs = append(extraBaseArgs, baseArgs...)
	}

	countsCTESQL, _, err := sq.Select("course_id", "count(*) AS n").From("matched").GroupBy("course_id").ToSql()
	if err != nil {
		return r.ResourceCounts{}, r.ErrUnavailable
	}
	requestedCTESQL, requestedArgs, err := sq.Select("key", "value").From("jsonb_each(?::jsonb)").ToSql()
	if err != nil {
		return r.ResourceCounts{}, r.ErrUnavailable
	}
	_ = requestedArgs

	courseRowsSub := sq.Select("req.key", "COALESCE(sum(c.n), 0) AS n").
		From("requested req").
		LeftJoin("counts c ON jsonb_exists(req.value, c.course_id)").
		GroupBy("req.key")
	coursesAggSQL, _, err := sq.Select(`jsonb_agg(jsonb_build_object('course_id', key, 'count', n) ORDER BY key COLLATE "C")`).
		FromSelect(courseRowsSub, "rows").
		Prefix("COALESCE((").
		Suffix("), '[]'::jsonb)").
		ToSql()
	if err != nil {
		return r.ResourceCounts{}, r.ErrUnavailable
	}
	totalSubSQL, _, err := parenSubquery(sq.Select("count(*)").From("matched")).ToSql()
	if err != nil {
		return r.ResourceCounts{}, r.ErrUnavailable
	}

	if groupField == nil {
		cteArgs := append(append([]any{}, baseArgs...), string(refs))
		query, args, err := psql.Select().
			Column(sq.Expr("jsonb_build_object('total', "+totalSubSQL+", 'courses', "+coursesAggSQL+")")).
			Prefix(
				"WITH matched AS MATERIALIZED ("+baseSQL+"), counts AS ("+countsCTESQL+"), requested AS ("+requestedCTESQL+")",
				cteArgs...,
			).ToSql()
		if err != nil {
			return r.ResourceCounts{}, r.ErrUnavailable
		}
		var raw []byte
		err = t.tx.QueryRow(t.ctx, query, args...).Scan(&raw)
		return decodeOne[r.ResourceCounts](raw, err)
	}

	var groupsBuilder sq.SelectBuilder
	var ungroupedBuilder sq.SelectBuilder
	var groupsOrder string
	switch groupField.Kind {
	case "integer":
		groupsBuilder = sq.Select(
			"((group_attr->>'number')::bigint)::text AS k",
			"jsonb_build_object('number', (group_attr->>'number')::bigint) AS v",
			"count(*) AS n",
			"(group_attr->>'number')::bigint AS ord",
		).From("matched").
			Where("group_attr IS NOT NULL").
			Where("jsonb_exists(group_attr, 'number')").
			Where("jsonb_typeof(group_attr->'number') = 'number'").
			GroupBy("(group_attr->>'number')::bigint")
		groupsOrder = "ord DESC"
		ungroupedBuilder = sq.Select("count(*)").
			From("matched").
			Where("group_attr IS NULL OR NOT jsonb_exists(group_attr, 'number') OR jsonb_typeof(group_attr->'number') <> 'number'")
	case "choice":
		optionIDs := make([]string, 0, len(groupField.Options))
		for _, opt := range groupField.Options {
			optionIDs = append(optionIDs, opt.ID)
		}
		groupsBuilder = sq.Select(
			"(group_attr->>'option') AS k",
			"jsonb_build_object('option', group_attr->>'option') AS v",
			"count(*) AS n",
		).Column(sq.Expr("array_position(?::text[], group_attr->>'option') AS ord", optionIDs)).
			From("matched").
			Where(sq.Expr("group_attr->>'option' = ANY(?::text[])", optionIDs)).
			GroupBy("(group_attr->>'option')")
		groupsOrder = `ord ASC NULLS LAST, k COLLATE "C" ASC`
		ungroupedBuilder = sq.Select("count(*)").
			From("matched").
			Where(sq.Expr("(group_attr->>'option' = ANY(?::text[])) IS NOT TRUE", optionIDs))
	case "text":
		groupsBuilder = sq.Select(
			"(group_attr->>'text') AS k",
			"jsonb_build_object('text', group_attr->>'text') AS v",
			"count(*) AS n",
		).From("matched").
			Where("COALESCE(group_attr->>'text', '') <> ''").
			GroupBy("(group_attr->>'text')")
		groupsOrder = `k COLLATE "C" ASC`
		ungroupedBuilder = sq.Select("count(*)").
			From("matched").
			Where("COALESCE(group_attr->>'text', '') = ''")
	default:
		return r.ResourceCounts{}, r.ErrInput
	}

	groupedCTESQL, groupedCTEArgs, err := sq.Select("*").
		FromSelect(groupsBuilder, "candidates").
		OrderBy(groupsOrder).
		Limit(maxResourceCountGroups + 1).
		ToSql()
	if err != nil {
		return r.ResourceCounts{}, r.ErrUnavailable
	}

	visibleGroupsSub := sq.Select("*").
		From("grouped").
		OrderBy(groupsOrder).
		Limit(maxResourceCountGroups)
	groupsAggSQL, groupsAggArgs, err := sq.Select("jsonb_agg(jsonb_build_object('key', k, 'value', v, 'count', n) ORDER BY "+groupsOrder+")").
		FromSelect(visibleGroupsSub, "visible_groups").
		Prefix("COALESCE((").
		Suffix("), '[]'::jsonb)").
		ToSql()
	if err != nil {
		return r.ResourceCounts{}, r.ErrUnavailable
	}
	truncatedSQL, truncatedArgs, err := parenSubquery(
		sq.Select().Column(sq.Expr("count(*) > ?", maxResourceCountGroups)).From("grouped"),
	).ToSql()
	if err != nil {
		return r.ResourceCounts{}, r.ErrUnavailable
	}
	ungroupedSQL, ungroupedArgs, err := parenSubquery(ungroupedBuilder).ToSql()
	if err != nil {
		return r.ResourceCounts{}, r.ErrUnavailable
	}

	cteArgs := make([]any, 0, len(baseArgs)+1+len(groupedCTEArgs))
	cteArgs = append(cteArgs, baseArgs...)
	cteArgs = append(cteArgs, string(refs))
	cteArgs = append(cteArgs, groupedCTEArgs...)

	selectArgs := make([]any, 0, 1+len(groupsAggArgs)+len(truncatedArgs)+len(ungroupedArgs))
	selectArgs = append(selectArgs, groupField.Key)
	selectArgs = append(selectArgs, groupsAggArgs...)
	selectArgs = append(selectArgs, truncatedArgs...)
	selectArgs = append(selectArgs, ungroupedArgs...)

	query, args, err := psql.Select().
		Column(sq.Expr(
			"jsonb_build_object('total', "+totalSubSQL+", 'courses', "+coursesAggSQL+", 'group_by', ?::text, 'groups', "+groupsAggSQL+", 'groups_truncated', "+truncatedSQL+", 'ungrouped_count', "+ungroupedSQL+")",
			selectArgs...,
		)).
		Prefix(
			"WITH matched AS MATERIALIZED ("+baseSQL+"), counts AS ("+countsCTESQL+"), requested AS ("+requestedCTESQL+"), grouped AS ("+groupedCTESQL+")",
			cteArgs...,
		).ToSql()
	if err != nil {
		return r.ResourceCounts{}, r.ErrUnavailable
	}
	var raw []byte
	err = t.tx.QueryRow(t.ctx, query, args...).Scan(&raw)
	return decodeOne[r.ResourceCounts](raw, err)
}

func (t *transaction) OwnResourceSummary(owner string) (r.OwnResourceSummary, error) {
	raw, err := t.q.OwnResourceSummary(t.ctx, owner)
	return decodeOne[r.OwnResourceSummary](raw, err)
}

func (t *transaction) DuplicateResources(school string, courseIDs []string, sha256, ownerKey string, limit int) ([]r.DuplicateResource, error) {
	rows, err := t.q.DuplicateResources(t.ctx, db.DuplicateResourcesParams{
		Column1: school,
		Column2: sha256,
		Column3: courseIDs,
		Column4: ownerKey,
		Limit:   int32(limit),
	})
	return decodeMany[r.DuplicateResource](rows, err)
}
