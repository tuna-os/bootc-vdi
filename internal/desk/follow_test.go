package desk

import "testing"

func TestNext(t *testing.T) {
	old, now := Template{"p-golden", "img:1"}, Template{"p-golden-2", "img:2"}
	s := func(golden, from string, taken bool) Session {
		return Session{VM: "p-1", Golden: golden, MadeFrom: from, Taken: taken, Ephemeral: true}
	}
	for name, c := range map[string]struct {
		image     string
		desktops  []Session
		templates []Template
		want      Step
		bad       bool
	}{
		"has it":                     {"img:1", []Session{s("p-golden", "p-golden", false)}, []Template{old}, Step{}, false},
		"new image":                  {"img:2", []Session{s("p-golden", "p-golden", false)}, []Template{old}, Step{Build: "img:2"}, false},
		"built, not used":            {"img:2", []Session{s("p-golden", "p-golden", false)}, []Template{old, now}, Step{From: "p-golden-2"}, false},
		"stopped half way":           {"img:2", []Session{s("p-golden-2", "p-golden-2", false), s("p-golden-2", "p-golden", false)}, []Template{old, now}, Step{From: "p-golden-2"}, false},
		"in use changes by itself":   {"img:2", []Session{s("p-golden-2", "p-golden", true)}, []Template{old, now}, Step{}, false},
		"back to the old one":        {"img:1", []Session{s("p-golden-2", "p-golden-2", false)}, []Template{old, now}, Step{From: "p-golden"}, false},
		"the one in use wins":        {"img:2", []Session{s("mine", "mine", false)}, []Template{now, {"mine", "img:2"}}, Step{}, false},
		"a template of another pool": {"img:2", []Session{s("p-golden", "p-golden", false)}, []Template{old, {"p-golden-x-golden", "img:2"}, {"q-golden", "img:2"}}, Step{Build: "img:2"}, false},
		"no image":                   {"", []Session{s("p-golden", "p-golden", false)}, []Template{old}, Step{}, true},
		"no pool":                    {"img:2", nil, []Template{old}, Step{}, true},
		"persistent":                 {"img:2", []Session{{VM: "p-1"}}, []Template{old}, Step{}, true},
	} {
		got, err := Next("p", c.image, c.desktops, c.templates)
		if got != c.want || (err != nil) != c.bad {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}
