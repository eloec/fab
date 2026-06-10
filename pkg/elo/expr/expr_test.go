package expr

import "testing"

func TestEval(t *testing.T) {
	env := Env{
		"current": map[string]any{"tier": "free", "risk_score": 87.5},
		"input":   map[string]any{"tier": "pro"},
		"object":  map[string]any{"fleet_id": "f_3", "flag_state": "IR"},
		"actor":   map[string]any{"fleet_id": "f_3", "roles": "analyst"},
	}
	cases := []struct {
		src  string
		want bool
	}{
		{"current.tier != input.tier", true},
		{"current.tier = input.tier", false},
		{"current.tier == 'free'", true},
		{"object.fleet_id = actor.fleet_id", true},
		{"current.risk_score >= 80", true},
		{"current.risk_score < 80", false},
		{"object.flag_state in ['IR', 'KP', 'RU']", true},
		{"object.flag_state in ['NO', 'DK']", false},
		{"current.tier = 'free' and current.risk_score > 50", true},
		{"current.tier = 'pro' or current.risk_score > 50", true},
		{"not (current.tier = 'pro')", true},
		{"missing.path = 'x'", false},
		{"missing.path != 'x'", true},
		{"true", true},
		{"false", false},
	}
	for _, c := range cases {
		got, err := Eval(c.src, env)
		if err != nil {
			t.Fatalf("Eval(%q): %v", c.src, err)
		}
		if got != c.want {
			t.Errorf("Eval(%q) = %v, want %v", c.src, got, c.want)
		}
	}
}

func TestEvalErrors(t *testing.T) {
	for _, src := range []string{
		"current.tier in 'free'", // in needs a list
		"'a' = 'a' extra",        // trailing tokens
	} {
		if _, err := Eval(src, Env{}); err == nil {
			t.Errorf("Eval(%q): expected error", src)
		}
	}
}
