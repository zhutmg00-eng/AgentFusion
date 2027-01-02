package turn

// A surface is freshly resolved before each model step; neither it nor a
// before/after observer may override the executor's own authorization.
type StepSurface struct {
	System string
	Specs  []any
}
type BeforeModelStep struct {
	Scope           Scope
	ModelID, System string
	Specs           []any
	Messages        []Object
}
type AfterModelStep struct {
	Scope   Scope
	Message Object
	Text    string
	Calls   []Object
}

func observe(f func() error) { defer func() { _ = recover() }(); _ = f() }
