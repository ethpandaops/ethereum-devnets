// Package devnets embeds the files devnetctl reads from the repository root,
// so a binary built from a commit validates and renders against that commit's
// schema and defaults.
package devnets

import "embed"

//go:embed schema/network.schema.json
var Schema []byte

//go:embed defaults/images.yaml
var DefaultImages []byte

//go:embed defaults/clouds.yaml
var DefaultClouds []byte

// Tooling holds each Kubernetes tool's chart and shared values, which
// devnetctl render completes for every network that lists the tool.
//
//go:embed defaults/tooling
var Tooling embed.FS
