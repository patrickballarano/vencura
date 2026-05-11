// configschema reflects on internal/config.Config and writes a JSON Schema
// to the path given by -out. The schema's property names match the
// `koanf:"..."` tags so it lines up exactly with what config.yaml expects;
// `jsonschema:"..."` tags on the struct fields surface as descriptions,
// defaults, enums, and min/max in the generated output. Editors with YAML
// LSP support (VSCode YAML, JetBrains) read the schema (referenced inline
// at the top of config.yaml) for autocomplete + typo highlighting.
//
// Wired into `make generate` via a //go:generate directive in
// internal/config/config.go. Don't run this manually — `make generate`
// regenerates everything that's generated and the verify-generated CI
// guardrail will fail if the committed schema drifts from the struct.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"os"

	"github.com/invopop/jsonschema"

	"github.com/patrickballarano/vencura/service/internal/config"
)

func main() {
	out := flag.String("out", "config-schema.json", "path to write the generated JSON schema")
	flag.Parse()

	r := &jsonschema.Reflector{
		// Read koanf tags as property names so the schema matches the yaml.
		FieldNameTag: "koanf",
		// Inline definitions instead of $ref-ing them. Editors handle this
		// fine and the resulting schema is easier to read by hand.
		DoNotReference: true,
		// Reject unknown keys in the yaml — that's the whole point of the
		// schema (typo defense).
		AllowAdditionalProperties: false,
		// Required-ness is a *runtime* concern (Validate() in config.go),
		// not a yaml-typing concern. Secrets like jwt_secret and the master
		// KEK live in env, not yaml; they should never trigger a "missing
		// required field" red squiggle in the editor. With this flag, only
		// fields explicitly tagged `jsonschema:"required=true"` are listed
		// as required. We tag none, so every field is optional in the yaml.
		RequiredFromJSONSchemaTags: true,
	}

	schema := r.Reflect(&config.Config{})
	schema.Title = "VenCura runtime config"
	schema.Description = "Layered config (defaults → config.yaml → env). " +
		"Env-var convention: VENCURA_<SECTION>__<FIELD>, e.g. " +
		"VENCURA_DATABASE__URL maps to Config.Database.URL. " +
		"This file is generated from internal/config/config.go via " +
		"`make generate`; do not hand-edit."

	data, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		log.Fatalf("configschema: marshal: %v", err)
	}
	// Trailing newline so editors that auto-format don't keep flagging the
	// committed file as missing one.
	data = append(data, '\n')

	if err := os.WriteFile(*out, data, 0o644); err != nil {
		log.Fatalf("configschema: write %s: %v", *out, err)
	}
}
