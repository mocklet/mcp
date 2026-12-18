package principal

import (
	"context"
	"testing"
)

func TestServiceTokenID(t *testing.T) {
	cases := map[string]string{"mst_abc_secret_with_underscores": "abc", "mst__x": "", "mst_abc": "", "eyJhbGciOi.x.y": "", " mst_p_s ": "p"}
	for token, want := range cases {
		got, ok := ServiceTokenID(token)
		if got != want || ok != (want != "") {
			t.Errorf("%q: got %q %v", token, got, ok)
		}
	}
}

func TestCanWriteAndContext(t *testing.T) {
	var nilP *Principal
	if nilP.CanWrite() || nilP.String() != "anonymous" {
		t.Fatal("nil principal")
	}
	if !(&Principal{Kind: KindServiceToken}).CanWrite() {
		t.Fatal("service tokens are not scope-restricted")
	}
	if (&Principal{Kind: KindOAuth, Scopes: []string{ScopeRead}}).CanWrite() {
		t.Fatal("read scope must not write")
	}
	p := &Principal{Kind: KindOAuth, Scopes: []string{ScopeRead, ScopeWrite}, Key: "user:1"}
	if !p.CanWrite() || From(With(context.Background(), p)) != p || From(context.Background()) != nil {
		t.Fatal("context round trip")
	}
}
