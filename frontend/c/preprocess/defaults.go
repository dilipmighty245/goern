package preprocess

// defaultDefines are the macros every file starts with. They are those c2cpg
// gives CDT (parser/DefaultDefines.scala): the standard-type macros of GCC 13
// for 64-bit Arm Linux, MSVC's sized integer keywords, the C11 keywords CDT does
// not know, and the calling conventions as attributes, plus the standard
// predefined macros. The values are fixed so that a graph does not depend on the
// compiler of the machine that builds it.
var defaultDefines = []Define{
	{"__STDC__", "1"}, {"__STDC_VERSION__", "201710L"}, {"__STDC_HOSTED__", "1"},
	{"__GNUC__", "13"}, {"__GNUC_MINOR__", "2"}, {"__GNUC_PATCHLEVEL__", "0"},
	{"__CHAR_BIT__", "8"}, {"__SIZEOF_INT__", "4"}, {"__SIZEOF_LONG__", "8"}, {"__SIZEOF_POINTER__", "8"},
	{"__DATE__", `"Jan  1 1970"`}, {"__TIME__", `"00:00:00"`},

	{"__int8", "char"}, {"__int16", "short"}, {"__int32", "int"}, {"__int64", "long long"},
	{"_Alignas(x)", ""},
	{"_Thread_local", "__thread"},

	{"__CHAR16_TYPE__", "short unsigned int"}, {"__CHAR32_TYPE__", "unsigned int"},
	{"__INT16_TYPE__", "short int"}, {"__INT32_TYPE__", "int"}, {"__INT64_TYPE__", "long int"}, {"__INT8_TYPE__", "signed char"},
	{"__INTMAX_TYPE__", "long int"}, {"__INTPTR_TYPE__", "long int"},
	{"__INT_FAST16_TYPE__", "long int"}, {"__INT_FAST32_TYPE__", "long int"}, {"__INT_FAST64_TYPE__", "long int"}, {"__INT_FAST8_TYPE__", "signed char"},
	{"__INT_LEAST16_TYPE__", "short int"}, {"__INT_LEAST32_TYPE__", "int"}, {"__INT_LEAST64_TYPE__", "long int"}, {"__INT_LEAST8_TYPE__", "signed char"},
	{"__PTRDIFF_TYPE__", "long int"}, {"__SIG_ATOMIC_TYPE__", "int"}, {"__SIZE_TYPE__", "long unsigned int"},
	{"__UINT16_TYPE__", "short unsigned int"}, {"__UINT32_TYPE__", "unsigned int"}, {"__UINT64_TYPE__", "long unsigned int"}, {"__UINT8_TYPE__", "unsigned char"},
	{"__UINTMAX_TYPE__", "long unsigned int"}, {"__UINTPTR_TYPE__", "long unsigned int"},
	{"__UINT_FAST16_TYPE__", "long unsigned int"}, {"__UINT_FAST32_TYPE__", "long unsigned int"}, {"__UINT_FAST64_TYPE__", "long unsigned int"}, {"__UINT_FAST8_TYPE__", "unsigned char"},
	{"__UINT_LEAST16_TYPE__", "short unsigned int"}, {"__UINT_LEAST32_TYPE__", "unsigned int"}, {"__UINT_LEAST64_TYPE__", "long unsigned int"}, {"__UINT_LEAST8_TYPE__", "unsigned char"},
	{"__WCHAR_TYPE__", "unsigned int"}, {"__WINT_TYPE__", "unsigned int"},

	{"__fastcall", "__attribute((fastcall))"}, {"__cdecl", "__attribute((cdecl))"}, {"__pascal", "__attribute((pascal))"},
}
