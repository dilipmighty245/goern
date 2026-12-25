package scan

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
	"goern/query/taint"
)

// javaCatalog follows the Java bundles of Joern's querydb (scanners.java: DangerousFunctions,
// SQLInjection, CrossSiteScripting, CertificateChecks, CryptographyMisuse). Joern's queries name
// library methods by the full name its symbol solver gives them, and flow into the parameters of
// the external method stubs it creates; Goern has neither, so a call is matched by the class,
// the method name and the argument count that the frontend records (a library call whose
// signature it cannot solve is java.security.MessageDigest.getInstance:<unresolvedSignature>(1))
// and a flow ends at the argument of the call. The Android bundles need the app manifest and
// Joern's Android overlay, and SpringExpressionLanguageInjection needs annotations: the frontend
// now creates ANNOTATION nodes (frontend/java/annotations.go), but the bundle is not ported yet.
var javaCatalog = []Rule{
	{ID: "java.call-to-exec", Name: "Dangerous function java.lang.Runtime.exec used", Description: "A call to java.lang.Runtime.exec could result in a potential remote code execution. Joern's query originally matched the method by its bare full name and found nothing; upstream fixed that to match the full name with its signature, and this rule flags the same calls.", CWE: "CWE-78", Language: "java", Tags: []string{"badfn", "default"}},
	{ID: "java.sql-injection", Name: "SQL injection: a parameter is used in an insecure database API call", Description: "A parameter of a Spring handler (a method returning ModelAndView) reaches the first parameter of a method named query.", CWE: "CWE-89", Language: "java", Tags: []string{"sqlInjection", "default"}},
	{ID: "java.xss-servlet", Name: "Reflected cross-site scripting: servlet returns HTTP input in the response", Description: "The result of HttpServletRequest.getParameter reaches PrintWriter.println on the writer of an HttpServletResponse.", CWE: "CWE-79", Language: "java", Tags: []string{"xss", "default"}},
	{ID: "java.ineffective-certificate-check", Name: "Ineffective certificate validation: the validation result is always positive", Description: "A certificate validation method (HostnameVerifier.verify, X509ExtendedTrustManager.check*Trusted) consists of a prologue copying arguments to locals followed by a return.", CWE: "CWE-295", Language: "java", Tags: []string{"badimpl", "default"}},
	{ID: "java.unsafe-crypto-hash-algo", Name: "Unsafe cryptographic hash algorithm used", Description: "The literal \"MD5\" or \"SHA-1\" reaches MessageDigest.getInstance.", CWE: "CWE-327", Language: "java", Tags: []string{"cryptography", "default"}},
	{ID: "java.low-pbe-key-iterations", Name: "Low number of iterations detected for password-based encryption", Description: "A number below 1000 reaches the constructor of PBEKeySpec.", CWE: "CWE-916", Language: "java", Tags: []string{"cryptography", "default"}},
}

func init() { catalog = append(catalog, javaCatalog...) }

func javaRule(id string) int {
	for i, rule := range catalog {
		if rule.ID == id {
			return i
		}
	}
	panic("scan: unknown rule " + id)
}

// javaMethod is the class and method of a call's full name ("java.io.PrintWriter.println:..."
// is "java.io.PrintWriter.println") and its argument count, where the signature gives it.
func javaMethod(fullName string) (method string, arguments int) {
	colon := strings.Index(fullName, ":")
	if colon < 0 {
		return fullName, -1
	}
	method = fullName[:colon]
	open := strings.LastIndex(fullName, "(")
	if open < 0 || !strings.HasSuffix(fullName, ")") {
		return method, -1
	}
	list := fullName[open+1 : len(fullName)-1]
	if strings.HasPrefix(fullName[colon+1:], "<unresolvedSignature>") {
		if count, err := strconv.Atoi(list); err == nil {
			return method, count
		}
		return method, -1
	}
	if list == "" {
		return method, 0
	}
	return method, strings.Count(list, ",") + 1
}

// calledJavaMethod reports whether a call is of the library method and takes that many arguments
// (a negative count accepts any).
func calledJavaMethod(store *graph.Graph, call schema.NodeID, method string, arguments int) bool {
	name, count := javaMethod(store.String(call, schema.MethodFullName))
	return name == method && (arguments < 0 || count < 0 || count == arguments)
}

var (
	weakAlgorithm = regexp.MustCompile(`^(?:"MD5"|"SHA-1")$`)
	numberLiteral = regexp.MustCompile(`^\d+$`)
)

func runJava(ctx context.Context, store *graph.Graph, options Options, report Report) (Report, error) {
	report.Language = "java"
	report.Coverage = "partial Java catalog following Joern's Java queries; library methods are matched by class, name and argument count because there is no symbol solver; candidates require review; no-path results are not a safety verdict"
	chosen := make(map[string]bool)
	for _, rule := range javaCatalog {
		chosen[rule.ID] = options.selected(rule)
	}
	ids := map[string]int{}
	for _, rule := range javaCatalog {
		ids[rule.ID] = javaRule(rule.ID)
	}
	var weak, numbers []schema.NodeID
	var hashSinks, pbeSinks, querySinks, printSinks []schema.NodeID
	var requestCalls, writerCalls []schema.NodeID
	var sinks []sink
	flag := func(rule string, node schema.NodeID) {
		if len(report.Findings) >= options.MaxFindings {
			report.Truncated = true
			report.Reasons = appendOnce(report.Reasons, "findings")
			return
		}
		report.Findings = append(report.Findings, Finding{RuleID: rule, Kind: "call", Source: node, Sink: node, Elements: []Location{location(store, node)}})
	}
	first, end := store.NodeRange(schema.Literal)
	for node := first; node < end; node++ {
		code := store.String(node, schema.Code)
		if weakAlgorithm.MatchString(code) {
			weak = append(weak, node)
		}
		if numberLiteral.MatchString(code) {
			numbers = append(numbers, node)
		}
	}
	// arguments are the values passed to a library method: the receiver is a class name or an object
	// whose flows into the method are not what the queries ask about.
	arguments := func(call schema.NodeID) []schema.NodeID {
		var result []schema.NodeID
		cursor := store.Out(call, schema.Argument)
		for cursor.Next() {
			if store.Int(cursor.Node(), schema.ArgumentIndex) >= 1 {
				result = append(result, cursor.Node())
			}
		}
		return result
	}
	first, end = store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if uint32(call)&255 == 0 {
			if err := ctx.Err(); err != nil {
				return report, err
			}
		}
		name := store.String(call, schema.Name)
		if strings.HasPrefix(name, "<operator>.") {
			continue
		}
		switch {
		case calledJavaMethod(store, call, "java.lang.Runtime.exec", -1):
			if chosen["java.call-to-exec"] {
				flag("java.call-to-exec", call)
			}
		case calledJavaMethod(store, call, "java.security.MessageDigest.getInstance", -1):
			hashSinks = append(hashSinks, arguments(call)...)
		case calledJavaMethod(store, call, "javax.crypto.spec.PBEKeySpec.<init>", -1):
			pbeSinks = append(pbeSinks, arguments(call)...)
		case calledJavaMethod(store, call, "javax.servlet.http.HttpServletRequest.getParameter", 1):
			requestCalls = append(requestCalls, call)
		case calledJavaMethod(store, call, "javax.servlet.http.HttpServletResponse.getWriter", 0):
			writerCalls = append(writerCalls, call)
		case calledJavaMethod(store, call, "java.io.PrintWriter.println", 1):
			printSinks = append(printSinks, call)
		}
		if name == "query" && chosen["java.sql-injection"] {
			if argument := argumentOf(store, call, 1); argument != 0 {
				querySinks = append(querySinks, argument)
			}
		}
	}
	// Joern's sources and sinks of the SQL query are parameters: those of the methods that return a
	// ModelAndView, and the first parameter of every method named query.
	var handlerParameters []schema.NodeID
	first, end = store.NodeRange(schema.Method)
	for method := first; method < end; method++ {
		name := store.String(method, schema.Name)
		returnsModel := false
		cursor := store.Out(method, schema.AST)
		var parameters []schema.NodeID
		for cursor.Next() {
			switch store.NodeKind(cursor.Node()) {
			case schema.MethodReturn:
				returnsModel = store.String(cursor.Node(), schema.TypeFullName) == "org.springframework.web.servlet.ModelAndView"
			case schema.MethodParameterIn:
				parameters = append(parameters, cursor.Node())
			}
		}
		if returnsModel {
			handlerParameters = append(handlerParameters, parameters...)
		}
		if name == "query" && chosen["java.sql-injection"] {
			for _, parameter := range parameters {
				if store.Int(parameter, schema.Index) == 1 {
					querySinks = append(querySinks, parameter)
				}
			}
		}
	}
	for _, node := range hashSinks {
		if chosen["java.unsafe-crypto-hash-algo"] {
			sinks = append(sinks, sink{node, ids["java.unsafe-crypto-hash-algo"]})
		}
	}
	for _, node := range pbeSinks {
		if chosen["java.low-pbe-key-iterations"] {
			sinks = append(sinks, sink{node, ids["java.low-pbe-key-iterations"]})
		}
	}
	for _, node := range querySinks {
		sinks = append(sinks, sink{node, ids["java.sql-injection"]})
	}
	sourcesFor := func(rule int) []schema.NodeID {
		switch catalog[rule].ID {
		case "java.unsafe-crypto-hash-algo":
			return weak
		case "java.low-pbe-key-iterations":
			return numbers
		case "java.sql-injection":
			return handlerParameters
		}
		return nil
	}
	if err := search(ctx, store, options, &report, len(weak)+len(numbers)+len(handlerParameters), sourcesFor, sinks); err != nil {
		return report, err
	}
	// Joern keeps a number only when it is below 1000.
	kept := report.Findings[:0]
	for _, finding := range report.Findings {
		if finding.RuleID == "java.low-pbe-key-iterations" {
			if number, err := strconv.Atoi(store.String(finding.Source, schema.Code)); err != nil || number >= 1000 {
				continue
			}
		}
		kept = append(kept, finding)
	}
	report.Findings = kept
	if chosen["java.xss-servlet"] {
		if err := javaCrossSiteScripting(ctx, store, options, &report, requestCalls, writerCalls, printSinks, flag); err != nil {
			return report, err
		}
	}
	if chosen["java.ineffective-certificate-check"] {
		if err := javaCertificateChecks(ctx, store, flag); err != nil {
			return report, err
		}
	}
	return report, ctx.Err()
}

// javaCrossSiteScripting is Joern's xssServlet: println calls on the writer of a response whose
// argument is a request parameter. The finding is the println call.
func javaCrossSiteScripting(ctx context.Context, store *graph.Graph, options Options, report *Report, requests, writers, prints []schema.NodeID, flag func(string, schema.NodeID)) error {
	if len(requests) == 0 || len(writers) == 0 {
		return nil
	}
	for _, call := range prints {
		receiver, value := argumentOf(store, call, 0), argumentOf(store, call, 1)
		if receiver == 0 || value == 0 {
			continue
		}
		limits := options.Taint
		limits.MaxPaths = 1
		onWriter, err := reaches(ctx, store, receiver, writers, limits)
		if err != nil || !onWriter {
			if err != nil {
				return err
			}
			continue
		}
		fromRequest, err := reaches(ctx, store, value, requests, limits)
		if err != nil {
			return err
		}
		if fromRequest {
			flag("java.xss-servlet", call)
		}
	}
	return nil
}

// javaCertificateChecks is Joern's certChecks: the validators named there, with their signatures,
// whose first statement after the prologue (arguments copied into locals) is a return in a void
// method, or the literal true (1 in bytecode) followed by one. The query reads the control flow graph, as Joern does.
func javaCertificateChecks(ctx context.Context, store *graph.Graph, flag func(string, schema.NodeID)) error {
	validators := map[string][]string{
		"verify":             {"boolean(java.lang.String,javax.net.ssl.SSLSession)"},
		"checkClientTrusted": {"void(java.security.cert.X509Certificate[],java.lang.String,java.net.Socket)", "void(java.security.cert.X509Certificate[],java.lang.String,javax.net.ssl.SSLEngine)"},
		"checkServerTrusted": {"void(java.security.cert.X509Certificate[],java.lang.String,java.net.Socket)", "void(java.security.cert.X509Certificate[],java.lang.String,javax.net.ssl.SSLEngine)"},
	}
	index, err := analysis.NewIndex(ctx, store)
	if err != nil {
		return err
	}
	cfg := analysis.LoadRelation(store, schema.CFG)
	isPrologue := func(node schema.NodeID) bool {
		var check func(schema.NodeID) bool
		check = func(node schema.NodeID) bool {
			switch store.NodeKind(node) {
			case schema.Identifier:
				cursor := store.Out(node, schema.Ref)
				for cursor.Next() {
					if store.NodeKind(cursor.Node()) != schema.Local {
						return false
					}
				}
				return true
			case schema.Call:
				if store.String(node, schema.MethodFullName) != "<operator>.assignment" {
					return false
				}
				cursor := store.Out(node, schema.Argument)
				for cursor.Next() {
					if !check(cursor.Node()) {
						return false
					}
				}
				return true
			}
			return false
		}
		return check(node)
	}
	for _, method := range index.Methods {
		signatures, ok := validators[store.String(method, schema.Name)]
		if !ok {
			continue
		}
		matched := false
		for _, signature := range signatures {
			matched = matched || store.String(method, schema.Signature) == signature
		}
		if !matched {
			continue
		}
		next := cfg.Out(method)
		if len(next) == 0 {
			continue
		}
		node := next[0]
		// Goern's control flow graph runs through the parameters, Joern's does not.
		for steps := 0; steps < 1024 && store.NodeKind(node) == schema.MethodParameterIn; steps++ {
			successors := cfg.Out(node)
			if len(successors) == 0 {
				node = 0
				break
			}
			node = successors[0]
		}
		for steps := 0; node != 0 && steps < 1024 && isPrologue(node); steps++ {
			successors := cfg.Out(node)
			if len(successors) == 0 {
				node = 0
				break
			}
			node = successors[0]
		}
		if node == 0 {
			continue
		}
		switch store.NodeKind(node) {
		case schema.Return:
			if strings.HasPrefix(store.String(method, schema.Signature), "void(") {
				flag("java.ineffective-certificate-check", node)
			}
		case schema.Literal:
			if code := store.String(node, schema.Code); code != "1" && code != "true" {
				continue
			}
			all := true
			for _, successor := range cfg.Out(node) {
				all = all && store.NodeKind(successor) == schema.Return
			}
			if all {
				flag("java.ineffective-certificate-check", node)
			}
		}
	}
	return nil
}

// reaches reports whether a value flows from one of the sources to the sink node.
func reaches(ctx context.Context, store *graph.Graph, sinkNode schema.NodeID, sources []schema.NodeID, limits taint.Options) (bool, error) {
	result, err := taint.ReachableByFlows(ctx, store, []schema.NodeID{sinkNode}, sources, limits)
	return len(result.Paths) > 0, err
}
