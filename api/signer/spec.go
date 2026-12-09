package signer

import "sync"

// Routed is GetSpec's spec, parsed once and shared: read it, never change it.
var Routed = sync.OnceValues(GetSpec)
