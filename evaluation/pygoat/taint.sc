import io.joern.dataflowengineoss.language.*
import io.joern.dataflowengineoss.queryengine.{EngineConfig, EngineContext}
import io.joern.joerncli.CpgBasedTool
import io.shiftleft.codepropertygraph.generated.nodes.{AstNode, CfgNode}
import io.shiftleft.semanticcpg.language.*
import java.nio.file.{Files, Paths}

def describe(node: AstNode): ujson.Value = {
  val method = node match {
    case cfgNode: CfgNode => cfgNode.method.fullName
    case _               => ""
  }
  ujson.Obj("id" -> node.id.toString, "kind" -> node.label, "code" -> node.code,
    "line" -> node.lineNumber.getOrElse(0), "file" -> node.file.name.headOption.getOrElse(""), "method" -> method)
}

@main def taint(cpgPath: String, casesPath: String, outputPath: String, scope: String = "application") = {
  implicit val engineContext: EngineContext = EngineContext(
    config = EngineConfig(maxCallDepth = 8, maxArgsToAllow = 128, maxOutputArgsExpansion = 128)
  )
  val store = CpgBasedTool.loadFromFile(cpgPath)
  val results = ujson.Arr()
  val report = ujson.Obj("engine" -> "Joern", "scope" -> scope, "maxCallDepth" -> 8,
    "maxArgsToAllow" -> 128, "maxOutputArgsExpansion" -> 128, "exportPathLimit" -> 200,
    "semantics" -> "Joern DefaultSemantics; no injected dependency or sanitizer summaries",
    "nodes" -> store.graph.nodeCount, "edges" -> store.graph.edgeCount, "results" -> results)
  try {
    val cases = ujson.read(Files.readString(Paths.get(casesPath))).arr.filter { testCase =>
      scope == "with-dependencies" || testCase("scope").str == "application"
    }
    cases.foreach { testCase =>
      val started = System.nanoTime()
      val sourceFile = testCase("file").str
      val sinkFile = testCase.obj.get("sinkFile").map(_.str).getOrElse(sourceFile)
      val sourceLine = testCase("sourceLine").num.toInt
      val sinkLine = testCase("sinkLine").num.toInt
      val sources: List[AstNode] = if (testCase.obj.get("sourceKind").exists(_.str == "parameter")) {
        store.method.nameExact(testCase("sourceMethod").str).filter(_.filename == sourceFile)
          .parameter.nameExact(testCase("sourceName").str).toList
      } else {
        store.call.code(testCase("sourceRegex").str).filter { call =>
          call.lineNumber.contains(sourceLine) && call.method.filename == sourceFile
        }.toList
      }
      val sinkCalls = store.call.nameExact(testCase("sinkName").str).filter { call =>
        call.lineNumber.contains(sinkLine) && call.method.filename == sinkFile
      }.toList
      val sinkArguments = sinkCalls.iterator.argument.filter { argument =>
        testCase.obj.get("sinkArgumentName") match {
          case Some(name) => argument.argumentName.contains(name.str)
          case None      => argument.argumentIndex == testCase("sinkArgument").num.toInt
        }
      }.toList
      val paths = sinkArguments.iterator.reachableByFlows(sources).toList
      val ordered = paths.sortBy(path => (path.elements.size, path.elements.map(_.id).mkString(",")))
      val exported = ordered.take(200).map { path =>
        val elements = path.elements.map(describe)
        val packages = elements.flatMap { node =>
          val filename = node("file").str
          if (filename.startsWith("requests/")) Some("requests")
          else if (filename.startsWith("urllib3/")) Some("urllib3")
          else None
        }.distinct.sorted
        val applicationMethods = elements.filter { node =>
          !node("file").str.startsWith("requests/") && !node("file").str.startsWith("urllib3/")
        }.map(_("method").str).filter(_.nonEmpty).distinct
        ujson.Obj("elements" -> ujson.Arr.from(elements), "dependencyPackages" -> ujson.Arr.from(packages),
          "applicationInterprocedural" -> (applicationMethods.size > 1))
      }
      val result = ujson.Obj("case" -> testCase, "sourceCount" -> sources.size,
        "sinkCallCount" -> sinkCalls.size, "sinkArgumentCount" -> sinkArguments.size,
        "sources" -> ujson.Arr.from(sources.map(describe)),
        "sinkCalls" -> ujson.Arr.from(sinkCalls.map(describe)),
        "pathCount" -> paths.size, "exportTruncated" -> (paths.size > 200),
        "elapsedMillis" -> ((System.nanoTime() - started) / 1000000.0),
        "paths" -> ujson.Arr.from(exported))
      results.value += result
      Files.writeString(Paths.get(outputPath), ujson.write(report, indent = 2))
      println(s"${testCase("id").str}: sources=${sources.size} sinks=${sinkArguments.size} paths=${paths.size}")
    }
  } finally {
    store.close()
  }
}
