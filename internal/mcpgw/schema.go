package mcpgw

// SchemaVersion is the mcp-gateway.db schema version this program writes (PRAGMA user_version after OpenStore): the
// number of migration steps it knows. `personal-agent-club doctor` compares a database against it without migrating.
func SchemaVersion() int { return len(migrations) }
