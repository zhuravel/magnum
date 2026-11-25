package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/textx"
)

// A service of the machine the review daemon says is down (its record in
// kv) is a line of `magnum status` that needs you, with its fix, and a fact
// of the screens' titles; one whose line was lifted (it answered: the record
// stays for the flap rule) is neither.
func TestStatusSaysADownServiceNeedsYou(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	mysql := services.Service{Kind: services.KindMySQL, Network: "tcp", Addr: "127.0.0.1:3306"}
	redis := services.Service{Kind: services.KindRedis, Network: "tcp", Addr: "127.0.0.1:6379"}
	since := now.Add(-20 * time.Minute)
	recs := []engine.ServiceRecord{
		{Service: mysql, Cause: services.CauseRefuses, Repos: []string{"example/shop"},
			Period: services.Period{Since: since, Said: since.Add(2 * time.Minute)}},
		{Service: redis, Cause: services.CauseRefuses, Repos: []string{"example/shop"},
			Period: services.Period{Since: since, Said: since.Add(2 * time.Minute), Answered: now.Add(-time.Minute), LiftSaid: now.Add(-time.Minute)}},
	}
	raw, err := json.Marshal(recs)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVServices, string(raw)); err != nil {
		t.Fatal(err)
	}
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	statusRender(&b, r)
	out := b.String()
	actContains(t, out,
		"needs you: MySQL on 127.0.0.1:3306 refuses since "+textx.Clock(since, now)+
			": start it in your database app; reviews of example/shop wait for it",
		"magnum checks it every minute and goes on by itself once it answers")
	if bytes.Contains(b.Bytes(), []byte("Redis on")) {
		t.Fatalf("a lifted line shown:\n%s", out)
	}
	f := screenFacts(ctx, d)
	if len(f.ServicesDown) != 1 || f.ServicesDown[0].Service != "MySQL on 127.0.0.1:3306" || !f.ServicesDown[0].Since.Equal(since) {
		t.Fatalf("the titles' facts %+v, want MySQL's alone", f.ServicesDown)
	}
}

// A service of the machine within its grace (its record in kv, nothing said
// yet) is held, never needing you: `magnum status` says "held: Redis on
// 127.0.0.1:6379 refuses (since …)" with no fix, and the titles' fact says
// it is held ("held: Redis on 127.0.0.1:6379 down 1m"); past the grace the
// same service is a line that needs you (TestStatusSaysADownServiceNeedsYou).
func TestStatusSaysADownServiceWithinItsGraceIsHeld(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	redis := services.Service{Kind: services.KindRedis, Network: "tcp", Addr: "127.0.0.1:6379"}
	since := now.Add(-90 * time.Second)
	raw, err := json.Marshal([]engine.ServiceRecord{{Service: redis, Cause: services.CauseRefuses, Repos: []string{"example/shop"},
		Period: services.Period{Since: since}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVServices, string(raw)); err != nil {
		t.Fatal(err)
	}
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	statusRender(&b, r)
	out := b.String()
	actContains(t, out, "held: Redis on 127.0.0.1:6379 refuses (since "+textx.Clock(since, now)+")\n")
	if strings.Contains(out, "needs you") || strings.Contains(out, "start it") {
		t.Fatalf("a service within its grace said as needing you:\n%s", out)
	}
	f := screenFacts(ctx, d)
	if len(f.ServicesDown) != 1 || !f.ServicesDown[0].Held || !f.ServicesDown[0].Since.Equal(since) {
		t.Fatalf("the titles' facts %+v, want Redis's, held", f.ServicesDown)
	}
}
