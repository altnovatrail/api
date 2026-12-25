package stops_test

import (
	"os"
	"slices"
	"testing"

	"github.com/altnovatrail/spec/types/formatv0"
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
	if none, err := (stops.Withdrawn{}).Load(t.Context(), pool); err != nil || none.Number() != 0 || none.Has("example/m", "sum") {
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
	set, err := (stops.Withdrawn{}).Load(t.Context(), pool)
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
	if before := (stops.Withdrawn{}).With(added[:1]); before.Number() != added[0].Number || !before.Has("example/m", "sum") ||
		before.WrongKey("example/m", "0.2.0", "sum") || before.Has("example/m", "pick") {
		t.Errorf("the Set up to the first stop = %+v, want that stop alone", before)
	}

	// The index withdraws a task of its own, and one the table stops too, for a
	// wrong key at another version than the table's.
	withdrawn := stops.In(formatv0.ModuleIndex{Modules: map[formatv0.ModuleID]map[formatv0.ModuleVersion]formatv0.Entry{
		"example/m": {
			"0.1.0": {WithdrawnTasks: formatv0.WithdrawnTasks{"sum": "wrong_key", "add": "answer_leak"}},
			"0.2.0": {},
		},
		"example/n": {"0.1.0": {WithdrawnTasks: formatv0.WithdrawnTasks{"pick": "a_later_reason"}}},
	}})
	both, err := withdrawn.Load(t.Context(), pool)
	if err != nil || both.Number() != set.Number() {
		t.Fatalf("the last stop beside an index = %d, %v; want the table's, %d", both.Number(), err, set.Number())
	}
	if modules, ids := both.Tasks(); !slices.Equal(modules, []string{"example/m", "example/m", "example/m", "example/n"}) ||
		!slices.Equal(ids, []string{"add", "pick", "sum", "pick"}) {
		t.Errorf("the tasks of both lists = %v, %v; want each once", modules, ids)
	}
	if !both.Has("example/m", "add") || !both.Has("example/n", "pick") || both.Has("example/n", "sum") {
		t.Error("want the tasks the index withdraws stopped, whatever the reason, and no other")
	}
	if !both.WrongKey("example/m", "0.1.0", "sum") || !both.WrongKey("example/m", "0.2.0", "sum") ||
		both.WrongKey("example/m", "0.3.0", "sum") || both.WrongKey("example/m", "0.1.0", "add") {
		t.Error("want the key wrong at the version of each list, and at no other")
	}
	if alone := withdrawn.With(nil); alone.Number() != 0 || !alone.Has("example/m", "sum") || alone.Has("example/m", "pick") {
		t.Errorf("the Set of the index alone = %+v, want its tasks under no number", alone)
	}

	pool.Close()
	if _, err := (stops.Withdrawn{}).Load(t.Context(), pool); err == nil {
		t.Error("the stops of a database that is down were read")
	}
}
