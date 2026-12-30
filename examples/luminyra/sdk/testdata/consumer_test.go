package consumer_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/luminyra/atoll/sdk/go"
	"github.com/luminyra/beacon/sdk/go"
	"github.com/luminyra/bell/sdk/go"
	belladmin "github.com/luminyra/bell/sdk/go/admin"
	"github.com/luminyra/berth/sdk/go"
	berthconsole "github.com/luminyra/berth/sdk/go/console"
	"github.com/luminyra/coffer/sdk/go"
	"github.com/luminyra/crate/sdk/go"
	crateadmin "github.com/luminyra/crate/sdk/go/admin"
	"github.com/luminyra/fleet/sdk/go"
	"github.com/luminyra/lark/sdk/go"
	larkadmin "github.com/luminyra/lark/sdk/go/admin"
	"github.com/luminyra/mast/sdk/go"
	mastadmin "github.com/luminyra/mast/sdk/go/admin"
	"github.com/luminyra/murmur/sdk/go"
	murmuradmin "github.com/luminyra/murmur/sdk/go/admin"
	"github.com/luminyra/parley/sdk/go"
	parleyadmin "github.com/luminyra/parley/sdk/go/admin"
	"github.com/luminyra/pier/sdk/go"
	pieradmin "github.com/luminyra/pier/sdk/go/admin"
	"github.com/luminyra/quay/sdk/go"
	"github.com/luminyra/till/sdk/go"
	tilladmin "github.com/luminyra/till/sdk/go/admin"
	"github.com/luminyra/ward/sdk/go"
	wardadmin "github.com/luminyra/ward/sdk/go/admin"
	"github.com/luminyra/weir/sdk/go"
	weiradmin "github.com/luminyra/weir/sdk/go/admin"
	weirmeter "github.com/luminyra/weir/sdk/go/meter"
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
