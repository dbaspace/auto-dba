package hostlog

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestHostLogBindingPolicy(t *testing.T) {
	doc, e := os.ReadFile("../../docs/pat-host-log-binding.md")
	if e != nil {
		t.Fatal(e)
	}
	blocks := bytes.Split(doc, []byte("```json\n"))
	if len(blocks) != 5 {
		t.Fatal("incomplete binding examples")
	}
	read := func(i int, v any) {
		data, _, ok := bytes.Cut(blocks[i], []byte("\n```"))
		if !ok || Strict(data, v) != nil {
			t.Fatal("invalid example", i)
		}
	}
	at := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	var p Policy
	read(1, &p)
	for i := 2; i <= 3; i++ {
		var input map[string]any
		read(i, &input)
		if input["token_id"] != "pat-A" || input["policy_ref"] != "orders-read" || input["days"] != float64(2) {
			t.Fatal("request mismatch")
		}
	}
	var response struct {
		Approval string `json:"approval"`
		Message  string `json:"message"`
		Data     struct {
			Mode     string    `json:"mode"`
			Token    string    `json:"token_id"`
			Grant    string    `json:"grant_id"`
			LogGrant string    `json:"log_grant_id"`
			Until    time.Time `json:"expires_at"`
		} `json:"data"`
	}
	read(4, &response)
	r := response.Data
	draft, e := p.Preview("tenant-demo", "user-demo", r.Token, "orders-read", at)
	if e != nil || draft.Active() || draft.Mode != r.Mode || draft.Grant != r.Grant || draft.Fingerprint() == "" {
		t.Fatal("preview", e)
	}
	id := draft.Identity
	q := Query{Host: draft.Host, Directory: draft.Directory, Source: draft.Source}
	if _, e := p.BoundTarget(id, q, at); e == nil {
		t.Fatal("draft dispatch")
	}
	for _, bad := range []Identity{{Tenant: "other", User: id.User, Token: id.Token}, {Tenant: id.Tenant, User: "other", Token: id.Token}, {Tenant: id.Tenant, User: id.User, Token: "other"}} {
		if _, e := p.Preview(bad.Tenant, bad.User, bad.Token, draft.Ref, at); e == nil {
			t.Fatal("cross-identity preview")
		}
	}
	p.Bindings[0].Approval, p.Bindings[0].LogGrant = response.Approval, r.LogGrant
	b, e := p.BoundTarget(id, q, at)
	if e != nil || !b.Active() || b.Fingerprint() != draft.Fingerprint() {
		t.Fatal("activation", e)
	}
	if _, e := p.Draft(id, b.Ref, at); e == nil {
		t.Fatal("reused approved binding")
	}
	j, e := b.Job(q, Filter{}, "r", at, r.Until)
	if e != nil || j.Token != id.Token || j.Grant != id.Grant || !j.Expires.Equal(r.Until) || j.Version != 1 || len(j.Files) != 2 {
		t.Fatal("bound job", e)
	}
	wire, _ := json.Marshal(j)
	for _, private := range []string{"orders.log", b.Endpoint, b.Ref, b.LogGrant, b.Approval, "source_cidrs"} {
		if strings.Contains(string(wire), private) {
			t.Fatal("extra Agent data")
		}
	}
	if _, _, e := p.Resolve(id, q, Filter{}, "r", at); e == nil {
		t.Fatal("legacy lookup read bindings")
	}
	old := b.Rule
	old.Grant, old.Token = "legacy-grant", "legacy-token"
	p.Rules = []Rule{old}
	if _, _, e := p.Resolve(old.Identity, q, Filter{}, "r", at); e != nil {
		t.Fatal("mixed policy", e)
	}
	if _, e := p.BoundTarget(old.Identity, q, at); e == nil {
		t.Fatal("legacy inherited binding")
	}
	for _, tc := range []string{"dup", "ref", "approval", "mismatch", "expired", "endpoint", "mode", "manifest", "old", "future", "unaudited", "second-source"} {
		t.Run(tc, func(t *testing.T) {
			copy := p
			other := b
			switch tc {
			case "dup":
				copy.Bindings = append([]Binding{b}, other)
			case "ref", "approval", "second-source":
				other.Source = "second"
				if tc != "ref" {
					other.Ref = "other"
				}
				if tc != "approval" {
					other.Approval, other.LogGrant = "second", BindingPrefix+"second"
				}
				copy.Bindings = []Binding{b, other}
			case "mismatch":
				other.Approval = "unrelated"
			case "expired":
				other.Expires = at
			case "endpoint":
				other.Endpoint = "http://example.test"
			case "mode":
				other.Mode = ""
			case "manifest":
				other.Complete = false
			case "old":
				copy.Version = 1
			case "future":
				copy.Version = 3
			case "unaudited":
				copy.Audit = false
			}
			if len(copy.Bindings) == 1 {
				copy.Bindings = []Binding{other}
			}
			got, e := copy.BoundTarget(id, q, at)
			if tc == "second-source" {
				if e != nil || got.LogGrant != b.LogGrant {
					t.Fatal("ambiguous selection", e)
				}
			} else if e == nil {
				t.Fatal("invalid policy accepted")
			}
		})
	}
	p.Bindings = nil
	if p.Ready() {
		t.Fatal("v2 missing bindings")
	}
	p.Version = Version
	if _, _, e := p.Resolve(old.Identity, q, Filter{}, "r", at); e != nil {
		t.Fatal("legacy rollback", e)
	}
	if _, e := p.BoundTarget(id, q, at); e == nil {
		t.Fatal("binding reactivated after rollback")
	}
}
