package app

import (
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

func TestAccessOfMapsMeshLevel(t *testing.T) {
	cases := []struct {
		access *config.Access
		want   target.Level
	}{
		{nil, target.LevelNone},
		{&config.Access{Default: "operate"}, target.LevelNone},
		{&config.Access{Mesh: "view"}, target.LevelView},
		{&config.Access{Default: "none", Mesh: "operate"}, target.LevelOperate},
	}
	for _, c := range cases {
		if got := accessOf(config.Target{Access: c.access}).Mesh; got != c.want {
			t.Errorf("access %+v: mesh level %v, want %v", c.access, got, c.want)
		}
	}
}
