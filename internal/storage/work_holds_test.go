package storage

import (
	"context"
	"testing"
)

func TestReadWorkHoldsCountsEveryKindInOneRead(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	ctx := context.Background()
	counts, err := ReadWorkHolds(ctx, store)
	if err != nil || counts.Total() != 0 {
		t.Fatalf("empty counts=%+v err=%v", counts, err)
	}
	mustExec(t, store.DB(), `INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES('svc', 'acq:`+
		`0000000000000000000000000000000000000000000000000000000000000000', 1)`)
	mustExec(t, store.DB(), `INSERT INTO service_work_holds(service_id, hold_id, created_at_us, released_at_us) VALUES('svc', 'res:cmd_released', 1, 2)`)
	counts, err = ReadWorkHolds(ctx, store)
	if err != nil || counts.ManagerWork != 1 || counts.Total() != 1 {
		t.Fatalf("counts=%+v err=%v", counts, err)
	}
}

func TestServiceWorkHoldsSchemaRejectsBadRows(t *testing.T) {
	store := openTestStore(t, testProjectA, privateDBPath(t))
	for _, statement := range []string{
		`INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES('', 'res:cmd_x', 1)`,
		`INSERT INTO service_work_holds(service_id, hold_id, created_at_us, released_at_us) VALUES('svc', 'res:cmd_x', 5, 4)`,
		`INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES('svc', '', 1)`,
	} {
		if _, err := store.DB().Exec(statement); err == nil {
			t.Fatalf("accepted %s", statement)
		}
	}
	mustExec(t, store.DB(), `INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES('svc', 'res:cmd_x', 1)`)
	if _, err := store.DB().Exec(`INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES('svc', 'res:cmd_x', 2)`); err == nil {
		t.Fatal("duplicate hold id accepted")
	}
}
