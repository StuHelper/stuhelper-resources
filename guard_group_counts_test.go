package resources_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/httpapi"
)

func TestGuardGroupCountsBoundsReturnedGroups(t *testing.T) {
	h := uiResourceFixture(t)
	_, err := h.s.PutCategory(h.ctx, global, "guard-groups", "guard-groups", r.CategoryWrite{
		Names:   r.Names{"zh-CN": "分组测试"},
		Enabled: true,
		Fields:  []r.Field{{Key: "label", Names: r.Names{"zh-CN": "标签"}, Kind: "text", MaxLength: 20, Groupable: true}},
		GroupBy: "label",
	})
	must(t, err)
	_, err = h.admin.ExecContext(h.ctx, `
INSERT INTO resources.records(id,owner_key,school_id,state,active_id,proposal_id,data)
 SELECT 'guard-'||i,'synthetic','school','published','guard-version-'||i,'','{}'
 FROM generate_series(0,102) AS rows(i);
INSERT INTO resources.versions(id,resource_id,number,data)
 SELECT 'guard-version-'||i,'guard-'||i,1,jsonb_build_object('Version',jsonb_build_object(
  'state','published','metadata',jsonb_build_object('category_id','guard-groups',
   'title','group-'||lpad(i::text,3,'0'),
   'associations',jsonb_build_object('course_id','course'),
   'attributes',CASE WHEN i<102 THEN jsonb_build_object('label',jsonb_build_object('text','group-'||lpad(i::text,3,'0'))) ELSE '{}'::jsonb END)))
 FROM generate_series(0,102) AS rows(i)`)
	must(t, err)

	handler, err := httpapi.New(h.s, authenticator{})
	must(t, err)
	readCounts := func(extra string) r.ResourceCounts {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/resources/counts?school_id=school&category_id=guard-groups&course_ids=course"+extra, nil)
		req.Header.Set("Authorization", "Bearer reader")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		var result r.ResourceCounts
		if resp.Code != http.StatusOK {
			t.Fatalf("read counts status = %d", resp.Code)
		}
		must(t, json.Unmarshal(resp.Body.Bytes(), &result))
		return result
	}
	counts := readCounts("")
	if len(counts.Groups) != 100 || !counts.GroupsTruncated || counts.Groups[0].Key != "group-000" || counts.Groups[99].Key != "group-099" {
		t.Fatalf("returned group count = %d, truncated = %v", len(counts.Groups), counts.GroupsTruncated)
	}
	if counts.Total != 103 || len(counts.Courses) != 1 || counts.Courses[0].Count != 103 || counts.UngroupedCount != 1 {
		t.Fatalf("aggregate totals = %d, courses = %v, ungrouped = %d", counts.Total, counts.Courses, counts.UngroupedCount)
	}
	narrowed := readCounts("&query=group-000")
	if narrowed.Total != 1 || len(narrowed.Groups) != 1 || narrowed.GroupsTruncated {
		t.Fatalf("narrowed total = %d, groups = %d, truncated = %v", narrowed.Total, len(narrowed.Groups), narrowed.GroupsTruncated)
	}
}
