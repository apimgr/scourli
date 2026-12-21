//go:build freebsd || openbsd || netbsd

package svcmgr

import (
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestRcdTemplate(t *testing.T) {
	if rcdTemplate == "" {
		t.Fatal("rcdTemplate is empty")
	}

	required := []string{
		"#!/bin/sh",
		"# PROVIDE:",
		"# REQUIRE:",
		"scourli_enable",
		"/usr/sbin/daemon",
		"-P ${pidfile} -r -f /usr/local/bin/scourli",
		"start_precmd=\"scourli_prestart\"",
		"install -d -m 0755 /var/run/apimgr/scourli /var/log/apimgr/scourli",
	}

	for _, req := range required {
		if !contains(rcdTemplate, req) {
			t.Errorf("rcdTemplate missing required element: %q", req)
		}
	}
}

func TestServiceManagerStatusRCd(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	status, err := sm.statusRCd()
	_ = status
	_ = err
}

func TestParseBSDServiceEnabled(t *testing.T) {
	if enabled, found := parseBSDServiceEnabled(`scourli_enable="YES"`, "scourli_enable"); !found || !enabled {
		t.Fatalf("parseBSDServiceEnabled(YES) = %v, %v, want true, true", enabled, found)
	}
	if enabled, found := parseBSDServiceEnabled(`scourli_enable="NO"`, "scourli_enable"); !found || enabled {
		t.Fatalf("parseBSDServiceEnabled(NO) = %v, %v, want false, true", enabled, found)
	}
	if _, found := parseBSDServiceEnabled(`other_enable="YES"`, "scourli_enable"); found {
		t.Fatal("parseBSDServiceEnabled must not match a different service key")
	}
}

func TestServiceManagerInstallRCdError(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	err := sm.installRCd()
	_ = err
}

func TestServiceManagerUninstallRCd(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	err := sm.uninstallRCd()
	_ = err
}
