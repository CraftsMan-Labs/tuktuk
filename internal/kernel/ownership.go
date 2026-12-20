// Package kernel decides task ownership and joins from committed facts only.
package kernel

// Node is embedded in an engine task. The current fork is a dependency set;
// even after an any join, unfinished children still count against their owner.
type Node struct {
	ID       string
	Parent   *Node
	Terminal int // committed sequence, zero until settled

	live     int
	fork     []*Node
	join     string
	stopping bool
	outcome  string
}

func (n *Node) BeginJoin(join string, size int) {
	n.join = join
	n.fork = make([]*Node, 0, size)
}

func (n *Node) Attach(child *Node) {
	child.Parent = n
	n.fork = append(n.fork, child)
	n.live++
}

func (n *Node) EndJoin() {
	n.join, n.fork = "", nil
}

func (n *Node) HasLiveChildren() bool { return n.live != 0 }

func (n *Node) Complete(outcome string, stop bool) {
	n.outcome = outcome
	n.stopping = n.stopping || stop
}

func (n *Node) Settle(seq int, outcome string) {
	n.Terminal, n.outcome, n.stopping = seq, outcome, false
	if n.Parent != nil {
		n.Parent.live--
	}
}

// Commit order, not declaration order or observation time, chooses a winner.
func (n *Node) joined() (first, failure *Node, all bool) {
	all = true
	for _, child := range n.fork {
		if child.Terminal == 0 {
			all = false
			continue
		}
		if first == nil || child.Terminal < first.Terminal {
			first = child
		}
		if child.outcome != "completed" && (failure == nil || child.Terminal < failure.Terminal) {
			failure = child
		}
	}
	return
}

// A failed child blocks siblings even in the gap before the fail-fast owner
// records its cleanup intent. In that gap no sibling may start more work.
func (n *Node) Blocked() bool {
	for p := n; p != nil; p = p.Parent {
		if p.stopping {
			return true
		}
		if p.join == "failFast" {
			if _, failure, _ := p.joined(); failure != nil {
				return true
			}
		}
	}
	return false
}

type Action uint8

const (
	Wait Action = iota
	Resume
	Cleanup
	Finish
)

type Decision struct {
	Action  Action
	Outcome string
	Winner  string
}

// Control runs only at a safe point: the host must first reconcile any claim
// whose outcome is still unknown. Cleanup settles descendants before owners.
func (n *Node) Control(cleaning bool) Decision {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.stopping {
			if n.HasLiveChildren() {
				return Decision{}
			}
			return Decision{Action: Finish, Outcome: "cancelled"}
		}
	}
	if n.Parent.Blocked() {
		return Decision{}
	}
	if cleaning {
		if !n.HasLiveChildren() {
			return Decision{Action: Finish, Outcome: n.outcome}
		}
		return Decision{}
	}
	if n.stopping {
		return Decision{Action: Cleanup, Outcome: n.outcome}
	}
	if n.join != "" {
		first, failure, all := n.joined()
		if n.join == "failFast" && failure != nil {
			return Decision{Action: Cleanup, Outcome: failure.outcome, Winner: failure.ID}
		}
		if n.join == "any" && first != nil {
			return Decision{Action: Resume, Winner: first.ID}
		}
		if all {
			return Decision{Action: Resume}
		}
	}
	return Decision{}
}
