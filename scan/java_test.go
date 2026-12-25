//go:build cgo

package scan_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"goern/frontend/java"
	"goern/passes"
	"goern/scan"
)

func scanJava(tester *testing.T, files map[string]string, options scan.Options) scan.Report {
	tester.Helper()
	root := tester.TempDir()
	for name, code := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o700); err != nil {
			tester.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(code), 0o600); err != nil {
			tester.Fatal(err)
		}
	}
	base, _, err := java.Parse(context.Background(), root, java.Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	store, _, err := passes.Run(context.Background(), base, passes.Options{})
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	report, err := scan.Run(context.Background(), store, options)
	if err != nil {
		tester.Fatal(err)
	}
	return report
}

// rulesOf are the lines of the findings of a rule, sorted.
func rulesOf(report scan.Report, rule string) []uint32 {
	var lines []uint32
	for _, finding := range report.Findings {
		if finding.RuleID == rule {
			lines = append(lines, finding.Elements[len(finding.Elements)-1].Line)
		}
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i] < lines[j] })
	return lines
}

func TestJavaCryptographyRules(tester *testing.T) {
	report := scanJava(tester, map[string]string{"T.java": `import java.security.MessageDigest;
import javax.crypto.spec.PBEKeySpec;
public class T {
    void f(char[] d) throws Exception {
        MessageDigest a = MessageDigest.getInstance("MD5");
        String algo = "SHA-1";
        MessageDigest b = MessageDigest.getInstance(algo);
        MessageDigest c = MessageDigest.getInstance("SHA-256");
        PBEKeySpec low = new PBEKeySpec(d, null, 500, 64);
        PBEKeySpec high = new PBEKeySpec(d, null, 4000, 1024);
    }
}
`}, scan.Options{})
	if got := rulesOf(report, "java.unsafe-crypto-hash-algo"); len(got) != 2 || got[0] != 5 || got[1] != 7 {
		tester.Fatalf("hash findings on lines %v", got)
	}
	found500 := false
	for _, finding := range report.Findings {
		if finding.RuleID == "java.low-pbe-key-iterations" {
			code := finding.Elements[0].Code
			found500 = found500 || code == "500"
			if code == "4000" || code == "1024" {
				tester.Fatalf("a number of %s iterations is flagged", code)
			}
		}
	}
	if !found500 || report.Language != "java" {
		tester.Fatalf("the low iteration count is not found: %+v", report.Findings)
	}
	if only := scanJava(tester, map[string]string{"T.java": "class T { void f() { Runtime r = null; r.exec(\"x\"); } }\n"}, scan.Options{Tags: []string{"cryptography"}}); len(only.Findings) != 0 {
		tester.Fatalf("tags: %+v", only.Findings)
	}
}

func TestJavaServletCrossSiteScripting(tester *testing.T) {
	code := `import javax.servlet.http.HttpServletRequest;
import javax.servlet.http.HttpServletResponse;
import java.io.PrintWriter;
public class S {
    void bad(HttpServletRequest req, HttpServletResponse resp) throws Exception {
        PrintWriter out = resp.getWriter();
        String name = req.getParameter("n");
        out.println(name);
    }
    void good(HttpServletRequest req, HttpServletResponse resp) throws Exception {
        PrintWriter out = resp.getWriter();
        String name = req.getParameter("n");
        out.println("fixed");
    }
}
`
	report := scanJava(tester, map[string]string{"S.java": code}, scan.Options{})
	if got := rulesOf(report, "java.xss-servlet"); len(got) != 1 || got[0] != 8 {
		tester.Fatalf("findings on lines %v: %+v", got, report.Findings)
	}
}

func TestJavaSQLInjectionAndExec(tester *testing.T) {
	report := scanJava(tester, map[string]string{"C.java": `import org.springframework.web.servlet.ModelAndView;
public class C {
    ModelAndView handle(String id) {
        query(id);
        return null;
    }
    void query(String sql) { }
    void run(Runtime rt, String cmd) throws Exception {
        rt.exec(cmd);
    }
}
`}, scan.Options{})
	if got := rulesOf(report, "java.sql-injection"); len(got) == 0 {
		tester.Fatalf("no SQL finding: %+v", report.Findings)
	}
	if got := rulesOf(report, "java.call-to-exec"); len(got) != 1 || got[0] != 9 {
		tester.Fatalf("exec findings on lines %v", got)
	}
}

func TestJavaCertificateChecks(tester *testing.T) {
	report := scanJava(tester, map[string]string{"V.java": `import javax.net.ssl.*;
import java.security.cert.X509Certificate;
import java.net.Socket;
public class V {
    public void checkServerTrusted(X509Certificate[] chain, String type, Socket socket) {
        return;
    }
    public void checkClientTrusted(X509Certificate[] chain, String type, Socket socket) {
        if (chain == null) throw new RuntimeException();
    }
}
`}, scan.Options{})
	if got := rulesOf(report, "java.ineffective-certificate-check"); len(got) != 1 || got[0] != 6 {
		tester.Fatalf("findings on lines %v: %+v", got, report.Findings)
	}
}

func certificateFindings(tester *testing.T, source string) []uint32 {
	tester.Helper()
	report := scanJava(tester, map[string]string{"V.java": `import javax.net.ssl.SSLEngine;
import javax.net.ssl.SSLSession;
import java.security.cert.X509Certificate;
import java.net.Socket;
` + source}, scan.Options{})
	return rulesOf(report, "java.ineffective-certificate-check")
}

func TestJavaCertificateChecksAllOverloads(tester *testing.T) {
	got := certificateFindings(tester, `class EngineTrust {
    public void checkClientTrusted(X509Certificate[] chain, String type, SSLEngine engine) { return; }
    public void checkServerTrusted(X509Certificate[] chain, String type, SSLEngine engine) { return; }
}
class SocketTrust {
    public void checkClientTrusted(X509Certificate[] chain, String type, Socket socket) { return; }
    public void checkServerTrusted(X509Certificate[] chain, String type, Socket socket) { return; }
}
`)
	if len(got) != 4 {
		tester.Fatalf("findings on lines %v, want 4", got)
	}
}

func TestJavaCertificateChecksHostnameVerifierReturningTrue(tester *testing.T) {
	got := certificateFindings(tester, `class TrueVerifier {
    public boolean verify(String hostname, SSLSession session) { return true; }
}
`)
	if len(got) != 1 {
		tester.Fatalf("a verifier that always returns true: findings on lines %v, want 1", got)
	}
}

func TestJavaCertificateChecksIgnoreFalseAndConditional(tester *testing.T) {
	got := certificateFindings(tester, `class FalseVerifier {
    public boolean verify(String hostname, SSLSession session) { return false; }
}
class ConditionalTrust {
    public void checkServerTrusted(X509Certificate[] chain, String type, SSLEngine engine) {
        if (engine != null) { return; }
        throw new IllegalArgumentException();
    }
}
`)
	if len(got) != 0 {
		tester.Fatalf("findings on lines %v, want none", got)
	}
}

func TestJavaCertificateChecksThroughWildcardImports(tester *testing.T) {
	report := scanJava(tester, map[string]string{"V.java": `import javax.net.ssl.*;
import java.security.cert.*;
import java.net.*;
class EngineTrust {
    public void checkClientTrusted(X509Certificate[] chain, String type, SSLEngine engine) { return; }
    public void checkServerTrusted(X509Certificate[] chain, String type, SSLEngine engine) { return; }
}
class SocketTrust {
    public void checkClientTrusted(X509Certificate[] chain, String type, Socket socket) { return; }
}
class TrueVerifier {
    public boolean verify(String hostname, SSLSession session) { return true; }
}
`}, scan.Options{})
	if got := rulesOf(report, "java.ineffective-certificate-check"); len(got) != 4 {
		tester.Fatalf("validators imported through wildcards: findings on lines %v, want 4", got)
	}
}
