package policy

import ()

// Words of --approve: each holds the operations that have it as their Class.
const (
	ClassSend   = "send"
	ClassEdit   = "edit"
	ClassDelete = "delete"
	ClassReact  = "react"
	ClassPress  = "press"
	ClassJoin   = "join"
	ClassAdmin  = "admin"
)

// Classes are the words that --approve takes.
var Classes = []string{ClassSend, ClassEdit, ClassDelete, ClassReact, ClassPress, ClassJoin, ClassAdmin}
