package ccswarm

import (
	"fmt"
)

func ExampleSwarm_Participants() {
	s := Swarm{
		Members:   []Member{{Name: "lead", Role: "coordinator"}},
		Subagents: []Member{{Name: "audit", Role: "subagent"}},
	}
	for m := range s.Participants() {
		fmt.Println(m.Name, m.Role)
	}
	// Output:
	// lead coordinator
	// audit subagent
}
