// Counts and data-flow results of a Joern CPG, for evaluation/compare/compare.py.
//   repl-bridge --script joern_measure.sc --param cpgPath=<cpg> --param specPath=<spec.json> --param outputPath=<out.json>
// spec.json: {"flows": [{"source": "<name regex>", "sink": "<name regex>", "argument": 1}, ...]}
import io.joern.dataflowengineoss.language.*
import io.joern.dataflowengineoss.queryengine.{EngineConfig, EngineContext}
import io.joern.joerncli.CpgBasedTool
import io.shiftleft.codepropertygraph.generated.nodes.{CfgNode, Call}
import io.shiftleft.semanticcpg.language.*
import java.nio.file.{Files, Paths}

@main def measure(cpgPath: String, specPath: String, outputPath: String) = {
  implicit val engineContext: EngineContext = EngineContext(
    config = EngineConfig(maxCallDepth = 8, maxArgsToAllow = 128, maxOutputArgsExpansion = 128)
  )
  val store = CpgBasedTool.loadFromFile(cpgPath)
  try {
    def edgesOf(label: String): Int = store.graph.allNodes.map(node => node.outE(label).size).sum
    val internalMethods = store.method.internal
    def calls = store.call
    val operatorCalls = calls.filter(_.name.startsWith("<operator>")).size
    val resolved = calls.filter(call => !call.name.startsWith("<operator>")).filter(_.callee.internal.nonEmpty).size
    val unresolved = calls.filter(call => !call.name.startsWith("<operator>")).filter(_.callee.internal.isEmpty).size
    val counts = ujson.Obj(
      "nodes" -> store.graph.nodeCount, "edges" -> store.graph.edgeCount,
      "files" -> store.file.size, "methods" -> internalMethods.size, "externalMethods" -> store.method.external.size,
      "typeDecls" -> store.typeDecl.internal.size, "calls" -> calls.size, "operatorCalls" -> operatorCalls,
      "resolvedCalls" -> resolved, "unresolvedCalls" -> unresolved, "identifiers" -> store.identifier.size,
      "locals" -> store.local.size, "parameters" -> store.parameter.size,
      "controlStructures" -> store.controlStructure.size, "literals" -> store.literal.size,
      "unknown" -> store.unknown.size, "reachingDefEdges" -> edgesOf("REACHING_DEF"),
      "cfgEdges" -> edgesOf("CFG"), "callEdges" -> edgesOf("CALL"),
      "refEdges" -> edgesOf("REF"), "cdgEdges" -> edgesOf("CDG")
    )
    val flows = ujson.Arr()
    val spec = ujson.read(Files.readString(Paths.get(specPath)))
    spec("flows").arr.foreach { item =>
      val started = System.nanoTime()
      val sources = store.call.name(item("source").str).toList
      val sinkCalls = store.call.name(item("sink").str).toList
      val position = item("argument").num.toInt
      val sinks = sinkCalls.iterator.argument.filter(_.argumentIndex == position).toList
      val paths = sinks.iterator.reachableByFlows(sources).toList
      val pairs = paths.map { path =>
        val first = path.elements.head
        val last = path.elements.last
        def where(node: io.shiftleft.codepropertygraph.generated.nodes.AstNode) =
          s"${node.file.name.headOption.getOrElse("")}:${node.lineNumber.getOrElse(0)}"
        s"${where(first)} -> ${where(last)}"
      }.distinct.sorted
      flows.value += ujson.Obj("source" -> item("source"), "sink" -> item("sink"), "argument" -> position,
        "sources" -> sources.size, "sinkArguments" -> sinks.size, "paths" -> paths.size,
        "pairs" -> ujson.Arr.from(pairs), "millis" -> ((System.nanoTime() - started) / 1000000.0))
    }
    Files.writeString(Paths.get(outputPath), ujson.write(ujson.Obj("counts" -> counts, "flows" -> flows), indent = 2))
    println(s"Wrote $outputPath")
  } finally {
    store.close()
  }
}
