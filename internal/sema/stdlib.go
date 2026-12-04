package sema

// StdlibSig is the signature of a builtin standard-library function.
type StdlibSig struct {
	Params []Type
	Ret    Type
}

// stdlibSigs lists the builtins that behave like ordinary functions: fixed
// arity, typed arguments, and a fixed result. Builtins with special lowering
// (println, box, push, and friends) stay in the checker switch.
var stdlibSigs = map[string]StdlibSig{
	// strings
	"trim":          {[]Type{String}, String},
	"contains":      {[]Type{String, String}, Bool},
	"starts_with":   {[]Type{String, String}, Bool},
	"ends_with":     {[]Type{String, String}, Bool},
	"to_upper":      {[]Type{String}, String},
	"to_lower":      {[]Type{String}, String},
	"replace":       {[]Type{String, String, String}, String},
	"split":         {[]Type{String, String}, &Slice{Elem: String}},
	"join":          {[]Type{&Slice{Elem: String}, String}, String},
	"parse_int":     {[]Type{String}, &ResultT{Ok: Int, Err: String}},
	"int_to_string": {[]Type{Int}, String},

	// math
	"abs":   {[]Type{Int}, Int},
	"min":   {[]Type{Int, Int}, Int},
	"max":   {[]Type{Int, Int}, Int},
	"sqrt":  {[]Type{Float}, Float},
	"floor": {[]Type{Float}, Float},
	"ceil":  {[]Type{Float}, Float},
	"pow":   {[]Type{Float, Float}, Float},

	// filesystem and environment
	"file_exists": {[]Type{String}, Bool},
	"read_text":   {[]Type{String}, &ResultT{Ok: String, Err: String}},
	"remove_file": {[]Type{String}, &ResultT{Ok: Bool, Err: String}},
	"env_var":     {[]Type{String}, &OptionT{Elem: String}},
	"exit":        {[]Type{Int}, VoidT},

	// sorting in place
	"sort_ints":    {[]Type{&Ptr{Elem: &Slice{Elem: Int}, Mut: true}}, VoidT},
	"sort_strings": {[]Type{&Ptr{Elem: &Slice{Elem: String}, Mut: true}}, VoidT},
}

// StdlibSigFor returns the signature of a standard-library builtin.
func StdlibSigFor(name string) (StdlibSig, bool) {
	sig, ok := stdlibSigs[name]
	return sig, ok
}
