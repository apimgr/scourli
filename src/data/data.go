package data

import _ "embed"

// DNSProviderCatalog contains embedded DNS challenge provider metadata.
//
//go:embed dns_providers.json
var DNSProviderCatalog []byte

// MIMERegistryVersion identifies the reviewed MIME database snapshot.
const MIMERegistryVersion = "v1.54.0"

// MIMERegistry contains the embedded MIME registry snapshot.
//
//go:embed mime_types.json
var MIMERegistry []byte
