package poll

import (
	"reflect"
	"strings"
	"testing"
)

func choices(ids ...string) Answer { return Answer{Choices: ids} }

func TestNormalizeRejectsWhatTheUICantProduce(t *testing.T) {
	cases := map[string]map[string]Answer{
		"unknown question":              {"q42": choices("x")},
		"unknown option":                {"clusters": choices("nine")},
		"two answers to single":         {"clusters": choices("one", "two_three")},
		"none combined with others":     {"pains": choices("none", "screenshots")},
		"knew all combined with others": {"discover": choices("knew_all", "mcp")},
		"choices on a text question":    {"better": choices("x")},
		"text too long":                 {"better": {Text: strings.Repeat("a", MaxTextRunes+1)}},
	}
	for name, answers := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Current.Normalize(answers); err == nil {
				t.Fatal("Normalize succeeded, want error")
			}
		})
	}
}

func TestNormalizeDropsStrandedBlockers(t *testing.T) {
	for _, status := range []string{"first_heard", "use"} {
		got, err := Current.Normalize(map[string]Answer{
			"cloud":         choices(status),
			"cloud_blocker": choices("price"),
		})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]Answer{"cloud": choices(status)}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %+v, want %+v", status, got, want)
		}
	}
}

func TestNormalizeKeepsBlockersForPeopleWhoKnowRadarCloud(t *testing.T) {
	for _, status := range []string{"heard", "looked", "tried"} {
		got, err := Current.Normalize(map[string]Answer{
			"cloud":         choices(status),
			"cloud_blocker": {Choices: []string{"price", "missing"}, Text: " SAML groups "},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := Answer{Choices: []string{"price", "missing"}, Text: "SAML groups"}
		if !reflect.DeepEqual(got["cloud_blocker"], want) {
			t.Fatalf("%s: cloud_blocker = %+v, want %+v", status, got["cloud_blocker"], want)
		}
	}
}

func TestNormalizeDropsAnOptionHiddenByAnEarlierAnswer(t *testing.T) {
	for clusters, want := range map[string]Answer{
		"one":       choices("slow"),
		"two_three": choices("one_by_one", "slow"),
	} {
		got, err := Current.Normalize(map[string]Answer{
			"clusters": choices(clusters),
			"pains":    choices("one_by_one", "slow"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got["pains"], want) {
			t.Fatalf("%s: pains = %+v, want %+v", clusters, got["pains"], want)
		}
	}
}

func TestNormalizeKeepsSelfHostedOnlyAfterAHostingObjection(t *testing.T) {
	for blocker, kept := range map[string]bool{"cant_connect": true, "not_comfortable": true, "price": false} {
		got, err := Current.Normalize(map[string]Answer{
			"cloud":         choices("heard"),
			"cloud_blocker": choices(blocker),
			"self_hosted":   choices("yes"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := got["self_hosted"]; ok != kept {
			t.Fatalf("%s: self_hosted kept = %v, want %v", blocker, ok, kept)
		}
	}
}

func TestNormalizeText(t *testing.T) {
	got, err := Current.Normalize(map[string]Answer{
		"q1":     {Choices: []string{"debug", "debug"}, Text: "ignored without other"},
		"better": {Text: "  faster logs  "},
		"role":   choices("devops_sre"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Answer{
		"q1":     choices("debug"),
		"better": {Text: "faster logs"},
		"role":   choices("devops_sre"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
