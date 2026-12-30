package consumer_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/luminyra/atoll/sdk"
	"github.com/luminyra/beacon/sdk"
	"github.com/luminyra/bell/sdk"
	belladmin "github.com/luminyra/bell/sdk/admin"
	"github.com/luminyra/berth/sdk"
	berthconsole "github.com/luminyra/berth/sdk/console"
	"github.com/luminyra/coffer/sdk"
	"github.com/luminyra/crate/sdk"
	crateadmin "github.com/luminyra/crate/sdk/admin"
	"github.com/luminyra/fleet/sdk"
	"github.com/luminyra/lark/sdk"
	larkadmin "github.com/luminyra/lark/sdk/admin"
	"github.com/luminyra/mast/sdk"
	mastadmin "github.com/luminyra/mast/sdk/admin"
	"github.com/luminyra/murmur/sdk"
	murmuradmin "github.com/luminyra/murmur/sdk/admin"
	"github.com/luminyra/parley/sdk"
	parleyadmin "github.com/luminyra/parley/sdk/admin"
	"github.com/luminyra/pier/sdk"
	pieradmin "github.com/luminyra/pier/sdk/admin"
	"github.com/luminyra/quay/sdk"
	"github.com/luminyra/till/sdk"
	tilladmin "github.com/luminyra/till/sdk/admin"
	"github.com/luminyra/ward/sdk"
	wardadmin "github.com/luminyra/ward/sdk/admin"
	"github.com/luminyra/weir/sdk"
	weiradmin "github.com/luminyra/weir/sdk/admin"
	weirmeter "github.com/luminyra/weir/sdk/meter"
)

// Keep all public entry points in one process to catch incompatible dependencies
// and duplicate protobuf registrations across services.
var _ = []any{
	atoll.New,
	beacon.New,
	bell.Dial,
	belladmin.Dial,
	berth.Dial,
	berthconsole.New,
	coffer.New,
	crate.Dial,
	crateadmin.Dial,
	fleet.NewJobs,
	lark.Dial,
	larkadmin.Dial,
	mast.Dial,
	mastadmin.Dial,
	murmur.Dial,
	murmuradmin.Dial,
	parley.Dial,
	parleyadmin.New,
	pier.New,
	pieradmin.New,
	quay.New,
	till.Dial,
	tilladmin.New,
	ward.Dial,
	wardadmin.Dial,
	weir.NewMember,
	weiradmin.New,
	weirmeter.New,
	(*coffer.Client).WaitApproval,
	(*coffer.Client).WaitInvocation,
	(*quay.Client).Routes,
	(*till.Client).WaitPayment,
}

func TestSeparateCredentials(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test.operator.token" {
			t.Error("missing operator token")
		}
		fmt.Fprint(w, `{"id":"operator"}`)
	})
	mux.HandleFunc("GET /v1/jobs/report", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer job-token" {
			t.Error("missing job grant")
		}
		fmt.Fprint(w, `{"id":"report","status":"succeeded","version":3,"result":"ready"}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	operators, err := tilladmin.New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	me, err := operators.Me(t.Context(), "test.operator.token")
	if err != nil || me.ID != "operator" {
		t.Fatalf("read operator: %v, id=%q", err, me.ID)
	}
	jobs, err := fleet.NewJobs(server.URL, "job-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	job, err := jobs.Wait(t.Context(), "report", 0)
	if err != nil || job.Result != "ready" {
		t.Fatalf("wait for job: %v, status=%q", err, job.Status)
	}
}
