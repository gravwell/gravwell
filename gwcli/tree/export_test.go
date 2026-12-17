package tree

// this package contains exported aliases to enable tests (and nothing else) to call private functions.

var (
	IsNoInteractive = isNoInteractive
	SkimPassFile    = skimPassFile
	IsNoColor       = isNoColor
	NewRoot         = newRoot
)
