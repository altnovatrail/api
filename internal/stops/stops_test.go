package stops_test

import (
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/altnovatrail/api/internal/stops"
	"github.com/altnovatrail/api/internal/store"
	"github.com/altnovatrail/api/internal/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// A task stopped is stopped at every version of its module, and its key is
// wrong at the versions stopped for that alone; the Set names the last stop. Of
// the stops up to a number, it is the Set of that time.
func TestASetSaysWhatIsStopped(t *testing.T) {
	t.Parallel()

	pool := storetest.DB(t)
	if none, err := stops.Load(t.Context(), pool); err != nil || none.Number() != 0 || none.Has("example/m", "sum") {
		t.Fatalf("the stops of a new database = %+v, %v; want none", none, err)
	}
	var added []store.StoppedTask
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) (err error) {
		added, err = store.StopTasks(t.Context(), tx, []store.StoppedTask{
			{ModuleID: "example/m", ModuleVersion: "0.1.0", TaskID: "sum", Reason: "answer_leak"},
			{ModuleID: "example/m", ModuleVersion: "0.2.0", TaskID: "sum", Reason: "wrong_key"},
			{ModuleID: "example/m", ModuleVersion: "0.1.0", TaskID: "pick", Reason: "unsuitable_content"},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	set, err := stops.Load(t.Context(), pool)
	if err != nil || set.Number() != added[2].Number {
		t.Fatalf("the last stop = %d, %v; want %d", set.Number(), err, added[2].Number)
	}
	for _, tc := range []struct {
		module, version, task string
		has, wrong            bool
	}{
		{"example/m", "0.1.0", "sum", true, false},
		{"example/m", "0.2.0", "sum", true, true},
		{"example/m", "0.3.0", "sum", true, false},
		{"example/m", "0.1.0", "pick", true, false},
		{"example/m", "0.2.0", "other", false, false},
		{"example/n", "0.2.0", "sum", false, false},
	} {
		if has, wrong := set.Has(tc.module, tc.task), set.WrongKey(tc.module, tc.version, tc.task); has != tc.has || wrong != tc.wrong {
			t.Errorf("%s %s %s: stopped %v, a wrong key %v; want %v and %v", tc.module, tc.version, tc.task, has, wrong, tc.has, tc.wrong)
		}
	}
	if modules, ids := set.Tasks(); !slices.Equal(modules, []string{"example/m", "example/m"}) || !slices.Equal(ids, []string{"pick", "sum"}) {
		t.Errorf("the tasks stopped = %v, %v; want each once", modules, ids)
	}
	if before := stops.Of(added[:1]); before.Number() != added[0].Number || !before.Has("example/m", "sum") ||
		before.WrongKey("example/m", "0.2.0", "sum") || before.Has("example/m", "pick") {
		t.Errorf("the Set up to the first stop = %+v, want that stop alone", before)
	}

	pool.Close()
	if _, err := stops.Load(t.Context(), pool); err == nil {
		t.Error("the stops of a database that is down were read")
	}
}
