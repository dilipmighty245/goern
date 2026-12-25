import java.io.IOException;
import java.lang.module.ModuleDescriptor;
import java.lang.reflect.Modifier;
import java.net.URI;
import java.nio.file.FileSystem;
import java.nio.file.FileSystems;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Map;
import java.util.TreeMap;
import java.util.TreeSet;
import java.util.stream.Stream;

/**
 * Prints the public top-level classes of every package that a module of the running JDK exports
 * without qualification, one line per package: "package: ClassA ClassB". The output is the data file
 * jdkclasses.txt of the Java frontend; regenerate it with
 *
 *   java frontend/java/tools/GenJdkIndex.java > frontend/java/jdkclasses.txt
 *
 * Only names are read: no class is initialised and no code of the JDK is copied.
 */
public class GenJdkIndex {
    public static void main(String[] arguments) throws IOException {
        FileSystem runtime = FileSystems.getFileSystem(URI.create("jrt:/"));
        Map<String, TreeSet<String>> packages = new TreeMap<>();
        for (Module module : ModuleLayer.boot().modules()) {
            for (ModuleDescriptor.Exports exports : module.getDescriptor().exports()) {
                if (exports.isQualified()) {
                    continue;
                }
                String name = exports.source();
                Path directory = runtime.getPath("/modules", module.getName(), name.replace('.', '/'));
                if (!Files.isDirectory(directory)) {
                    continue;
                }
                try (Stream<Path> entries = Files.list(directory)) {
                    entries.forEach(entry -> {
                        String file = entry.getFileName().toString();
                        if (!file.endsWith(".class") || file.contains("$") || file.equals("module-info.class") || file.equals("package-info.class")) {
                            return;
                        }
                        String simple = file.substring(0, file.length() - ".class".length());
                        try {
                            Class<?> type = Class.forName(name + "." + simple, false, ClassLoader.getSystemClassLoader());
                            if (Modifier.isPublic(type.getModifiers())) {
                                packages.computeIfAbsent(name, key -> new TreeSet<>()).add(simple);
                            }
                        } catch (ReflectiveOperationException | LinkageError ignored) {
                            // not loadable from here: not part of the visible API
                        }
                    });
                }
            }
        }
        StringBuilder out = new StringBuilder();
        out.append("# JDK ").append(Runtime.version()).append('\n');
        packages.forEach((name, classes) -> out.append(name).append(": ").append(String.join(" ", classes)).append('\n'));
        System.out.print(out);
    }
}
