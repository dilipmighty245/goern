package com.example.app;

import java.util.*;
import java.util.function.Function;
import static java.lang.Math.max;

@SuppressWarnings("unchecked")
public abstract class Stress<T extends Comparable<T>> implements Iterable<T>, AutoCloseable {
    private static final int LIMIT = 10;
    protected final Map<String, List<T>> map = new HashMap<>();
    private int[][] grid = new int[3][4];
    private final Function<Integer, Integer> inc = x -> x + 1;
    static { System.out.println("static"); }
    { counter++; }
    int counter;

    public Stress() { this(1); }
    public Stress(int n) { super(); counter = n; }

    @Override
    public Iterator<T> iterator() {
        return new Iterator<T>() {
            int i = 0;
            public boolean hasNext() { return i < 3; }
            public T next() { i++; return null; }
        };
    }

    abstract void run(String... args) throws Exception;

    <R> R convert(T value, Function<? super T, ? extends R> f) { return f.apply(value); }

    void flow(Object o, int k) {
        outer:
        for (int i = 0, j = 10; i < j; i++, j--) {
            if (o instanceof String s && s.length() > 2) { continue outer; }
            else if (o instanceof Integer n) { break; }
            var list = new ArrayList<String>();
            for (String item : list) { System.out.println(item); }
            for (char c : "abc".toCharArray()) { counter += c; }
        }
        try (java.io.InputStream in = new java.io.FileInputStream("x"); var other = open()) {
            in.read();
        } catch (java.io.IOException | RuntimeException e) {
            throw new IllegalStateException(e);
        } finally { counter = 0; }
        String r = switch (k) {
            case 1, 2 -> "a";
            case 3 -> { yield "b"; }
            default -> throw new IllegalArgumentException();
        };
        switch (o) {
            case String s when s.isEmpty() -> counter++;
            case Integer i -> counter--;
            default -> {}
        }
        synchronized (this) { counter++; }
        assert counter > 0 : "neg";
        Runnable run = () -> { Runnable inner = () -> System.out.println(this.counter); inner.run(); };
        Function<String, Integer> len = String::length;
        Supplier<List<String>> make = ArrayList::new;
        int[] arr = {1, 2, 3};
        long big = 0xFFFFL + 1_000L;
        double d = 1.5e3 + .5f;
        char ch = '\n';
        String text = """
            hello
            """;
        Object obj = (Object) (k > 0 ? "x" : 'y');
        int v = max(arr[0], arr.length) << 2 >>> 1;
        class Local { int z; Local(int z) { this.z = z; } }
        Local l = new Local(3);
        record Pair(int a, int b) {}
        Stress.Inner in2 = new Stress.Inner();
        int q = this.new Deep().x;
        Object cls = int[].class;
        do { k--; } while (k > 0);
    }

    static <U> void gen(List<? extends U> l) {}
    protected static class Inner { }
    class Deep { int x; }
    enum Level implements Runnable {
        LOW(1) { public void run() {} }, HIGH(2) { public void run() {} };
        private final int v;
        Level(int v) { this.v = v; }
    }
    record Rec<A>(A a, int b) implements java.io.Serializable {
        Rec { if (b < 0) throw new IllegalArgumentException(); }
        static Rec<String> of() { return new Rec<>("a", 1); }
    }
    @interface Marker { String value() default "x"; int[] nums() default {1}; }
    interface Visitor<R> { R visit(Stress<?> s); default void x() {} static void y() {} }
    public void close() {}
    private java.io.InputStream open() { return null; }
}
