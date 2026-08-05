package config

import (
	"reflect"
	"testing"
)

func TestParseAllowedHostsIncludesConcreteListenerAndExplicitHosts(t *testing.T) {
	t.Setenv("MUX_AGENT_ALLOWED_HOSTS", "agent.example,100.126.87.86,agent.example")
	hosts, err := parseAllowedHosts("0.0.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"agent.example", "100.126.87.86"}; !reflect.DeepEqual(hosts, want) {
		t.Errorf("hosts = %q, want %q", hosts, want)
	}

	t.Setenv("MUX_AGENT_ALLOWED_HOSTS", "")
	hosts, err = parseAllowedHosts("100.126.87.86")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"100.126.87.86"}; !reflect.DeepEqual(hosts, want) {
		t.Errorf("listener hosts = %q, want %q", hosts, want)
	}
}

func TestParseAllowedHostsRejectsAuthoritiesAndInvalidNames(t *testing.T) {
	for _, value := range []string{"http://agent.example", "agent.example:8787", "bad_host"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("MUX_AGENT_ALLOWED_HOSTS", value)
			if _, err := parseAllowedHosts("0.0.0.0"); err == nil {
				t.Fatalf("parseAllowedHosts(%q) unexpectedly succeeded", value)
			}
		})
	}
}

func TestParseOriginsAllowsExplicitRemoteOrigins(t *testing.T) {
	t.Setenv("MUX_AGENT_ALLOWED_ORIGINS", "http://100.126.87.86:3000,https://agent.example")
	origins, explicit, err := parseOrigins()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"http://100.126.87.86:3000", "https://agent.example"}
	if !explicit || !reflect.DeepEqual(origins, want) {
		t.Errorf("origins/explicit = %q/%t, want %q/true", origins, explicit, want)
	}
}
