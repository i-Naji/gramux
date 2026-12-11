package gramux

import (
	"embed"
	"io/fs"
)

//go:embed all:skills/telegram
var skills embed.FS

// Skill is the portable telegram skill: SKILL.md, its references and
// agents/openai.yaml, as installed by "gramux skill install".
func Skill() fs.FS {
	sub, err := fs.Sub(skills, "skills/telegram")
	if err != nil {
		panic(err)
	}
	return sub
}
