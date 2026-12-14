package builtin

import "github.com/lizongying/nolang/parser"

func init() {
	byteSlice := &parser.SliceType{Elem: parser.TypeByte}
	optionFd := &parser.NullableType{Type: parser.TypeFd}
	optionI64 := &parser.NullableType{Type: parser.TypeI64}
	// The seven flag-style raw builtins return ?no: nil = success, err(...) =
	// failure. There is no ok payload to set or read on the success path.
	optionNo := &parser.NullableType{Type: parser.TypeNo}

	BuiltinMethodList = append(BuiltinMethodList,
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-open",
			Params:       []parser.Type{parser.TypeStr, parser.TypeI64, parser.TypeI64},
			Return:       []parser.Type{optionFd},
			Doc:          "Open a file with portable raw VFS flags (?fs.fd)",
			ForwardFunc:  "raw-open",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-close",
			Params:       []parser.Type{parser.TypeFd},
			Return:       []parser.Type{optionNo},
			Doc:          "Close a raw VFS descriptor (?no)",
			ForwardFunc:  "raw-close",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-seek",
			Params:       []parser.Type{parser.TypeFd, parser.TypeI64, parser.TypeI64},
			Return:       []parser.Type{optionI64},
			Doc:          "Set or query the current raw file position (?i64)",
			ForwardFunc:  "raw-seek",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-pread",
			Params:       []parser.Type{parser.TypeFd, byteSlice, parser.TypeI64, parser.TypeI64},
			Return:       []parser.Type{optionI64},
			Doc:          "Positional raw read that preserves the current file position (?i64)",
			ForwardFunc:  "raw-pread",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-pwrite",
			Params:       []parser.Type{parser.TypeFd, byteSlice, parser.TypeI64, parser.TypeI64},
			Return:       []parser.Type{optionI64},
			Doc:          "Positional raw write that preserves the current file position (?i64)",
			ForwardFunc:  "raw-pwrite",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-ftruncate",
			Params:       []parser.Type{parser.TypeFd, parser.TypeI64},
			Return:       []parser.Type{optionNo},
			Doc:          "Truncate or extend a raw file (?no)",
			ForwardFunc:  "raw-ftruncate",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-fstat-size",
			Params:       []parser.Type{parser.TypeFd},
			Return:       []parser.Type{optionI64},
			Doc:          "Return the current raw file size (?i64)",
			ForwardFunc:  "raw-fstat-size",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-fsync",
			Params:       []parser.Type{parser.TypeFd},
			Return:       []parser.Type{optionNo},
			Doc:          "Durably flush a raw file (?no)",
			ForwardFunc:  "raw-fsync",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-fdatasync",
			Params:       []parser.Type{parser.TypeFd},
			Return:       []parser.Type{optionNo},
			Doc:          "Durably flush raw file data (?no)",
			ForwardFunc:  "raw-fdatasync",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-sync-dir",
			Params:       []parser.Type{parser.TypeStr},
			Return:       []parser.Type{optionNo},
			Doc:          "Durably flush directory entries when supported (?no)",
			ForwardFunc:  "raw-sync-dir",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-lock-range",
			Params:       []parser.Type{parser.TypeFd, parser.TypeI64, parser.TypeI64, parser.TypeI64, parser.TypeBool},
			Return:       []parser.Type{optionNo},
			Doc:          "Acquire a raw byte-range lock (?no)",
			ForwardFunc:  "raw-lock-range",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-unlock-range",
			Params:       []parser.Type{parser.TypeFd, parser.TypeI64, parser.TypeI64},
			Return:       []parser.Type{optionNo},
			Doc:          "Release a raw byte-range lock (?no)",
			ForwardFunc:  "raw-unlock-range",
		},
		BuiltinMethod{
			ReceiverType: ReceiverGlobal,
			MethodName:   "raw-capabilities",
			Params:       []parser.Type{},
			Return:       []parser.Type{parser.TypeI64},
			Doc:          "Return the raw VFS capability bitmask for the target",
			ForwardFunc:  "raw-capabilities",
		},
	)
}
