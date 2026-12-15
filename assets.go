package assets

import "embed"

//go:embed migrations/*.sql demo/seed.sql catalog-fields.json zhibang-contract-defaults.json
var Files embed.FS
