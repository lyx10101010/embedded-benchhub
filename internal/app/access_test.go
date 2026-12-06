package app

import (
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

func TestAccessOfMapsAgentsAndShare(t *testing.T) {
	const hubB = "00000000000000000000000000000002"
	cases := []struct {
		tc     config.Target
		agents target.Level
		others target.Level
		hubB   target.Level
	}{
		// Agents operate by default; other hubs get nothing.
		{config.Target{}, target.LevelOperate, target.LevelNone, target.LevelNone},
		{config.Target{Agents: "none"}, target.LevelNone, target.LevelNone, target.LevelNone},
		{config.Target{Agents: "view", Share: &config.Share{Others: "view"}}, target.LevelView, target.LevelView, target.LevelNone},
		{config.Target{Share: &config.Share{Hubs: []config.HubShare{{Hub: hubB, Name: "lab-b", Level: "manage"}}}}, target.LevelOperate, target.LevelNone, target.LevelManage},
	}
	for _, c := range cases {
		acc := accessOf(c.tc)
		if acc.Agents != c.agents || acc.Others != c.others || acc.Hubs[hubB] != c.hubB {
			t.Errorf("%+v: %+v", c.tc, acc)
		}
	}
}
