package adapter

import "fmt"

// NotInstalledError is returned when foundry.yaml selects an adapter whose
// provider SDK is not compiled into this fab binary (elo_adapters.md §2 lists
// providers like auth0, stripe, ses that need vendor SDKs). The factory is
// registered so `fab adapter available` can list it; building it produces
// this structured error naming the facade and how to add the implementation.
type NotInstalledError struct {
	Facade Facade
	Name   string
	Hint   string
}

func (e *NotInstalledError) Error() string {
	return fmt.Sprintf("adapter not installed: %s/%s — %s", e.Facade, e.Name, e.Hint)
}

// NotImplementedError is the structured error scaffolded adapter methods
// return until the FDE fills them in (`fab new adapter`, elo_adapters.md §8).
type NotImplementedError struct {
	Facade  Facade
	Adapter string
	Method  string
}

func (e *NotImplementedError) Error() string {
	return fmt.Sprintf("adapter %s/%s: %s is not implemented yet", e.Facade, e.Adapter, e.Method)
}
