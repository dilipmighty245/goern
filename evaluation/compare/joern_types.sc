// Type structure of a Joern CPG, in the shape of evaluation/compare/types/main.go, for compare_types.py.
//   repl-bridge --script joern_types.sc --param cpgPath=<cpg> --param outputPath=<out.json>
import io.joern.joerncli.CpgBasedTool
import io.shiftleft.codepropertygraph.generated.nodes.{Type, TypeDecl}
import io.shiftleft.semanticcpg.language.*
import java.nio.file.{Files, Paths}

@main def types(cpgPath: String, outputPath: String) = {
  val store = CpgBasedTool.loadFromFile(cpgPath)
  try {
    def fullNameOf(node: Any): String = node match {
      case t: Type     => t.fullName
      case d: TypeDecl => d.fullName
      case _           => ""
    }
    def edgeList(label: String): List[String] =
      store.typeDecl.l.flatMap(td => td.outE(label).map(edge => s"${td.filename}|${td.fullName}>${fullNameOf(edge.dst)}").toList).sorted

    val typeDecls = ujson.Arr.from(store.typeDecl.l.map { td =>
      ujson.Obj(
        "fullName" -> td.fullName, "name" -> td.name, "external" -> td.isExternal,
        "alias" -> td.aliasTypeFullName.getOrElse(""), "code" -> td.code,
        "line" -> td.lineNumber.map(_.intValue).getOrElse(0), "file" -> td.filename
      )
    })
    def edgesOf(label: String): Int = store.graph.allNodes.map(node => node.outE(label).size).sum
    val evalTypeBySource = store.graph.allNodes
      .filter(node => node.outE("EVAL_TYPE").nonEmpty)
      .toList
      .groupBy(_.label)
      .map { case (label, nodes) => label -> nodes.map(_.outE("EVAL_TYPE").size).sum }
    val counts = ujson.Obj(
      "ALIAS_OF" -> edgesOf("ALIAS_OF"), "INHERITS_FROM" -> edgesOf("INHERITS_FROM"),
      "EVAL_TYPE" -> edgesOf("EVAL_TYPE"), "DOMINATE" -> edgesOf("DOMINATE"),
      "POST_DOMINATE" -> edgesOf("POST_DOMINATE"), "REF" -> store.typ.l.map(_.outE("REF").size).sum
    )
    val result = ujson.Obj(
      "typeDecls" -> typeDecls,
      "types" -> ujson.Arr.from(store.typ.fullName.l.sorted),
      "edges" -> ujson.Obj(
        "ALIAS_OF" -> ujson.Arr.from(edgeList("ALIAS_OF")),
        "INHERITS_FROM" -> ujson.Arr.from(edgeList("INHERITS_FROM"))
      ),
      "counts" -> counts,
      "evalTypeBySource" -> ujson.Obj.from(evalTypeBySource.toList.sortBy(_._1).map { case (k, v) => k -> ujson.Num(v) })
    )
    Files.writeString(Paths.get(outputPath), ujson.write(result, indent = 2))
    println(s"Wrote $outputPath")
  } finally {
    store.close()
  }
}
