package geoip

import "testing"

func TestHasCountryDatabase(t *testing.T) {
	if (*Lookup)(nil).HasCountryDatabase() {
		t.Fatal("nil lookup reported a country database")
	}

	lookup := &Lookup{asnDB: &mmdbReader{}}
	if lookup.HasCountryDatabase() {
		t.Fatal("ASN database alone reported country data available")
	}

	lookup.countryDB = &mmdbReader{}
	if !lookup.HasCountryDatabase() {
		t.Fatal("loaded country database was not reported")
	}
}
