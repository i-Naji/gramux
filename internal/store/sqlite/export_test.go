package sqlite

// For the tests: the steps, Migrate with others, and OpenExisting once it has
// looked.
var (
	Migrations  = migrations
	MigrateWith = migrate
	OpenAsItIs  = open
)
