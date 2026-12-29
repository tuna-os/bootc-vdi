package desk

import (
	"slices"
	"testing"
)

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

func TestFresh(t *testing.T) {
	templates := []Template{{VM: "office-golden", Image: "a:1"}, {VM: "office-golden-2", Image: "a:2"}}
	got := Fresh("office", []Session{
		{VM: "office-1", Golden: "office-golden-2", MadeFrom: "office-golden-2"},
		{VM: "office-2", Golden: "office-golden-2", MadeFrom: "office-golden", Taken: true},
		{VM: "office-3", Golden: "deleted", MadeFrom: "office-golden"},
	}, templates)
	want := []State{
		{VM: "office-1", Pool: "office", State: "free", Image: "a:2"},
		{VM: "office-2", Pool: "office", State: "in use", Image: "a:1", Detail: "the next session gets a:2"},
		{VM: "office-3", Pool: "office", State: "free", Image: "a:1", Detail: "the next session gets template deleted"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}
