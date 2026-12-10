package resources_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/StuHelper/stuhelper-platform/outbox"
	r "github.com/StuHelper/stuhelper-resources"
	"github.com/StuHelper/stuhelper-resources/postgres"
)

func listPendingResourcesOutbox(t *testing.T, repo *postgres.Repository) []r.Envelope {
	t.Helper()
	rows, err := repo.Pool.Query(context.Background(), `
		SELECT payload FROM resources.outbox_events
		WHERE status = 'pending' AND next_attempt_at <= clock_timestamp()
		ORDER BY seq ASC
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []r.Envelope
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var env r.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		out = append(out, env)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func relayResourcesOutbox(t *testing.T, repo *postgres.Repository, limit int) []r.Envelope {
	t.Helper()
	q := repo.Outbox()
	if q == nil {
		t.Fatal("nil outbox queue")
	}
	var out []r.Envelope
	for len(out) < limit {
		remaining := limit - len(out)
		n, err := q.RelayBatch(context.Background(), repo.Pool, remaining, func(_ context.Context, ev outbox.Event) error {
			var env r.Envelope
			if err := json.Unmarshal(ev.Payload, &env); err != nil {
				return err
			}
			out = append(out, env)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	return out
}
