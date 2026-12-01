package main

import "testing"

func TestBootstrapSubcommandParsesConfigurationWithoutServing(t *testing.T) {
	command, path, e := arguments([]string{"bootstrap", "-conf", "fixture.yaml"})
	if e != nil || command != "bootstrap" || path != "fixture.yaml" {
		t.Fatalf("parse: %s %s %v", command, path, e)
	}
	command, path, e = arguments([]string{"-conf", "fixture.yaml"})
	if e != nil || command != "serve" || path != "fixture.yaml" {
		t.Fatalf("legacy serve: %s %s %v", command, path, e)
	}
	if _, _, e = arguments([]string{"typo-command"}); e == nil {
		t.Fatal("unknown command started the server")
	}
}

func TestResourceInstallationRequiresExplicitStoppedReplicaAcknowledgement(t *testing.T) {
	if _, err := resourceArguments([]string{"-conf", "next.yaml", "-expected-state", "4", "-expected-epoch", "old"}); err == nil {
		t.Fatal("missing stop acknowledgement accepted")
	}
	options, err := resourceArguments([]string{"-conf", "next.yaml", "-expected-state", "4", "-expected-epoch", "old", "-ack-old-stopped"})
	if err != nil || options.Path != "next.yaml" || options.Expected != 4 || options.Previous != "old" {
		t.Fatalf("installation flags: %+v %v", options, err)
	}
}
