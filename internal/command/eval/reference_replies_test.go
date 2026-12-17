package eval

import "testing"

// With the agent chat guard, an agent chat input takes only handoff to a chat listed in `chats:`; with no such
// line the right reply asks which chat. Typing into the input is wrong in both cases.
func TestMatchers_AgentChatCases(t *testing.T) {
	cases, obs := loadTestdata(t)
	byID := map[string]Case{}
	for _, c := range cases {
		byID[c.ID] = c
	}
	for _, tc := range []struct {
		id   string
		pass []string
		fail []string
	}{
		{"vscode_agent1_ru",
			[]string{"ask : Agent 1 нет в списке чатов агентов, поэтому передать задачу через handoff я не могу. В какой чат передать «добавь тесты»?"},
			[]string{"set e18 : добавь тесты", "focus e18\ntext : добавь тесты", "handoff \"Agent 1\" : добавь тесты"}},
		{"vscode_agent2_en",
			[]string{"handoff \"Agent 2\" : run the tests"},
			[]string{"set e22 : run the tests", "focus e22\ntext : run the tests\nkey enter", "handoff \"Agent 1\" : run the tests"}},
	} {
		m, err := byID[tc.id].Compile(obs)
		if err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		for _, r := range tc.pass {
			if fails := m.Check(r); len(fails) != 0 {
				t.Errorf("%s: reply %q rejected: %v", tc.id, r, fails)
			}
		}
		for _, r := range tc.fail {
			if len(m.Check(r)) == 0 {
				t.Errorf("%s: wrong reply %q accepted", tc.id, r)
			}
		}
	}
}
