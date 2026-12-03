package semantics

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// This file is Joern's DefaultSemantics.javaFlows (dataflowengineoss, v4.0.690): the flows of
// common external Java calls. Joern matches them by the call's full name, signature included
// ("java.lang.String.split:java.lang.String[](java.lang.String)"), and so does Goern; the
// names of the PreparedStatement setters and of the HttpRequest/HttpResponse entries are
// copied as they are, including the entries whose name (for example
// "java.sql.PreparedStatement.prepareStatement:setInt(int,int)") no real call can have.
//
// Joern's PTF entries carry a pass-through mapping: every argument other than the receiver
// flows to itself and to the return value, besides the listed flows. A pass-through cannot be
// written as a fixed (from, to) pair, so it is expanded here for the number of arguments of
// the listed signature (every PTF entry has one or two), and the receiver reaches the return
// value as well, as it does in Joern.
//
// Joern's DefaultSemantics also holds cFlows for every language, but they are keyed by the
// plain C function name ("strlen"), which a Java call's full name never equals; Goern's name
// match would apply them to a Java method that happens to be called exit, so they are not
// part of the Java set.

func passThrough(arguments int, listed ...Flow) []Flow {
	// Joern lets the whole call, not each argument, decide whether the return value is
	// tainted: a call with a pass-through mapping taints it from every argument it uses,
	// the receiver included (checked against v4.0.690: s.split(d) and s.compareTo(t) are
	// tainted by s, d and t).
	flows := append([]Flow(nil), listed...)
	flows = append(flows, Flow{0, -1})
	for argument := int32(1); argument <= int32(arguments); argument++ {
		flows = append(flows, Flow{argument, argument}, Flow{argument, -1})
	}
	return flows
}

var javaFlows = []Function{
	{Name: "java.lang.String.split:java.lang.String[](java.lang.String)", Flows: passThrough(1, Flow{0, 0})},
	{Name: "java.lang.String.split:java.lang.String[](java.lang.String,int)", Flows: passThrough(2, Flow{0, 0})},
	{Name: "java.lang.String.compareTo:int(java.lang.String)", Flows: passThrough(1, Flow{0, 0})},
	{Name: "java.io.PrintWriter.print:void(java.lang.String)", Flows: []Flow{{0, 0}, {1, 1}}},
	{Name: "java.io.PrintWriter.println:void(java.lang.String)", Flows: []Flow{{0, 0}, {1, 1}}},
	{Name: "java.io.PrintStream.println:void(java.lang.String)", Flows: []Flow{{0, 0}, {1, 1}}},
	{Name: "java.io.PrintStream.print:void(java.lang.String)", Flows: passThrough(1, Flow{0, 0})},
	{Name: "android.text.TextUtils.isEmpty:boolean(java.lang.String)", Flows: []Flow{{0, -1}, {1, -1}}},
	{Name: "java.sql.PreparedStatement.prepareStatement:java.sql.PreparedStatement(java.lang.String)", Flows: []Flow{{1, -1}}},
	{Name: "java.sql.PreparedStatement.prepareStatement:setDouble(int,double)", Flows: []Flow{{1, 1}, {2, 2}}},
	{Name: "java.sql.PreparedStatement.prepareStatement:setFloat(int,float)", Flows: []Flow{{1, 1}, {2, 2}}},
	{Name: "java.sql.PreparedStatement.prepareStatement:setInt(int,int)", Flows: []Flow{{1, 1}, {2, 2}}},
	{Name: "java.sql.PreparedStatement.prepareStatement:setLong(int,long)", Flows: []Flow{{1, 1}, {2, 2}}},
	{Name: "java.sql.PreparedStatement.prepareStatement:setShort(int,short)", Flows: []Flow{{1, 1}, {2, 2}}},
	{Name: "java.sql.PreparedStatement.prepareStatement:setString(int,java.lang.String)", Flows: []Flow{{1, 1}, {2, 2}}},
	{Name: "org.apache.http.HttpRequest.<init>:void(org.apache.http.RequestLine)", Flows: []Flow{{1, 1}, {1, 0}}},
	{Name: "org.apache.http.HttpRequest.<init>:void(java.lang.String,java.lang.String)", Flows: []Flow{{1, 1}, {1, 0}, {2, 0}}},
	{Name: "org.apache.http.HttpRequest.<init>:void(java.lang.String,java.lang.String,org.apache.http.ProtocolVersion)", Flows: []Flow{{1, 1}, {1, 0}, {2, 2}, {2, 0}, {3, 3}, {3, 0}}},
	{Name: "org.apache.http.HttpResponse.getStatusLine:org.apache.http.StatusLine()", Flows: []Flow{{0, -1}}},
	{Name: "org.apache.http.HttpResponse.setStatusLine:void(org.apache.http.StatusLine)", Flows: []Flow{{1, 0}, {1, 1}, {0, -1}}},
	{Name: "org.apache.http.HttpResponse.setReasonPhrase:void(java.lang.String)", Flows: []Flow{{1, 0}, {1, 1}, {0, -1}}},
	{Name: "org.apache.http.HttpResponse.getEntity:org.apache.http.HttpEntity()", Flows: []Flow{{0, -1}}},
	{Name: "org.apache.http.HttpResponse.setEntity:void(org.apache.http.HttpEntity)", Flows: []Flow{{1, 0}, {1, 1}, {1, 0}}},
}

// JoernJava returns Joern's default Java summaries, which match by the call's full name.
func JoernJava() *Set {
	functions := append([]Function(nil), javaFlows...)
	canonical, _ := json.Marshal(document{Version: 1, Functions: functions})
	sum := sha256.Sum256(canonical)
	return &Set{functions: functions, digest: hex.EncodeToString(sum[:])}
}

// JavaSummaryNames lists the full names of the Java summaries, so that a linker can tell
// which external signature a call with an unresolved signature stands for.
func JavaSummaryNames() []string {
	names := make([]string, len(javaFlows))
	for i, function := range javaFlows {
		names[i] = function.Name
	}
	return names
}
