import io.joern.joerncli.CpgBasedTool
import io.shiftleft.semanticcpg.language.*
import java.nio.file.{Files, Paths}

@main def inspect(cpgPath: String, outputPath: String) = {
  val store = CpgBasedTool.loadFromFile(cpgPath)
  try {
    val calls = store.call.filter { call =>
      val filename = call.method.filename
      filename.contains("dockerized_labs/") || filename.startsWith("requests/") || filename.startsWith("urllib3/")
    }.filter { call =>
      Set("get", "Popen", "execute", "eval", "loads", "load", "parseString", "write", "open",
        "create_blog_post", "render_template_string", "request", "urlopen", "_make_request").contains(call.name) ||
        call.code.startsWith("request.")
    }.map { call =>
      ujson.Obj(
        "id" -> call.id.toString,
        "file" -> call.method.filename,
        "line" -> call.lineNumber.getOrElse(0),
        "name" -> call.name,
        "code" -> call.code,
        "method" -> call.method.fullName,
        "callee" -> call.methodFullName,
        "resolvedCallees" -> ujson.Arr.from(call.callee.map { method =>
          ujson.Obj("fullName" -> method.fullName, "external" -> method.isExternal, "file" -> method.filename)
        }.toList.sortBy(_("fullName").str)),
        "arguments" -> ujson.Arr.from(call.argument.map { argument =>
          ujson.Obj("index" -> argument.argumentIndex, "name" -> argument.argumentName.getOrElse(""),
            "code" -> argument.code)
        })
      )
    }.toList.sortBy(value => (value("file").str, value("line").num, value("id").str))
    val result = ujson.Obj("calls" -> ujson.Arr.from(calls),
      "files" -> store.file.size, "methods" -> store.method.size,
      "nodes" -> store.graph.nodeCount, "edges" -> store.graph.edgeCount)
    Files.writeString(Paths.get(outputPath), ujson.write(result, indent = 2))
    println(s"Wrote call inventory to $outputPath")
  } finally {
    store.close()
  }
}
