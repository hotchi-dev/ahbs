package dev.hotchi.routesim;

import java.io.BufferedReader;
import java.io.BufferedWriter;
import java.io.IOException;
import java.io.UncheckedIOException;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;

/**
 * A {@link GameSession} backed by a simulator in any language. It starts the
 * program and talks over its stdin and stdout, one line each way. PROTOCOL.md
 * is the contract. Not thread-safe, like the game's client thread.
 */
public final class SimSession implements GameSession {
    private final Process process;
    private final BufferedWriter out;
    private final BufferedReader in;
    private final int minY, maxY;
    private Player player; // the state cannot change between ticks

    /** For example {@code new SimSession(List.of("./run", "serve", "saves/MyWorld"))}. */
    public SimSession(List<String> command) throws IOException {
        process = new ProcessBuilder(command).redirectError(ProcessBuilder.Redirect.INHERIT).start();
        out = process.outputWriter(StandardCharsets.UTF_8);
        in = process.inputReader(StandardCharsets.UTF_8);
        String[] v = ask("hello 1");
        if (!v[0].equals("1")) throw new IOException("the simulator speaks protocol " + v[0] + ", want 1");
        minY = Integer.parseInt(v[1]);
        maxY = Integer.parseInt(v[2]);
    }

    private String[] ask(String line) {
        try {
            out.write(line);
            out.write('\n');
            out.flush();
            String reply = in.readLine();
            if (reply == null) throw new IllegalStateException("the simulator stopped while answering: " + line);
            if (reply.equals("ok")) return new String[0];
            if (reply.startsWith("ok ")) return reply.substring(3).split(" ", -1);
            throw new IllegalStateException(line + ": " + reply);
        } catch (IOException e) {
            throw new UncheckedIOException(e);
        }
    }
    private static String text(String format, Object... args) {return String.format(Locale.ROOT, format, args);}
    private boolean yes(String line) {return ask(line)[0].equals("1");}

    @Override public Player player() {
        if (player != null) return player;
        String[] v = ask("player");
        if (v.length != 23) throw new IllegalStateException("player: want 23 values, have " + v.length);
        return player = new Player(Long.parseLong(v[0]), v[1], d(v[2]), d(v[3]), d(v[4]), d(v[5]), d(v[6]), d(v[7]),
            f(v[8]), f(v[9]), f(v[10]), Integer.parseInt(v[11]), f(v[12]), Integer.parseInt(v[13]), Integer.parseInt(v[14]),
            b(v[15]), b(v[16]), b(v[17]), b(v[18]), b(v[19]), b(v[20]), b(v[21]), b(v[22]));
    }
    private static double d(String s) {return Double.parseDouble(s);}
    private static float f(String s) {return Float.parseFloat(s);}
    private static boolean b(String s) {return s.equals("1");}

    @Override public List<Item> inventory() {
        var items = new ArrayList<Item>();
        for (String s : ask("inventory")) {
            String[] v = s.split(",");
            items.add(new Item(Integer.parseInt(v[0]), v[1], Integer.parseInt(v[2]), Integer.parseInt(v[3])));
        }
        return items;
    }
    private static Item item(int slot, String s) {
        if (s.equals("-")) return null;
        String[] v = s.split(",");
        return new Item(slot, v[0], Integer.parseInt(v[1]), Integer.parseInt(v[2]));
    }
    @Override public Menu menu() {
        String[] v = ask("menu");
        var data = new ArrayList<Integer>();
        if (!v[3].equals("-")) for (String s : v[3].split(",")) data.add(Integer.parseInt(s));
        var slots = new ArrayList<Item>();
        for (int i = 5; i < v.length; i++) {
            int cut = v[i].indexOf(',');
            slots.add(item(Integer.parseInt(v[i].substring(0, cut)), v[i].substring(cut + 1)));
        }
        return new Menu(Integer.parseInt(v[0]), v[1], Integer.parseInt(v[2]), data, slots, item(-1, v[4]));
    }
    @Override public List<Drop> drops(double x, double y, double z, double distance) {
        var drops = new ArrayList<Drop>();
        for (String s : ask("drops " + x + " " + y + " " + z + " " + distance)) {
            String[] v = s.split(",");
            drops.add(new Drop(Integer.parseInt(v[0]), v[1], Integer.parseInt(v[2]), d(v[3]), d(v[4]), d(v[5]), b(v[6])));
        }
        return drops;
    }
    /**
     * Points block reads at another dimension of an imported world. The game has
     * no such call, so it is not part of {@link GameSession}. For import checks.
     */
    public boolean inspect(String dimension) {return yes("dimension " + dimension);}

    @Override public boolean loaded(int x, int y, int z) {return yes(text("loaded %d %d %d", x, y, z));}
    @Override public String block(int x, int y, int z) {return ask(text("block %d %d %d", x, y, z))[0];}
    @Override public int minBuildHeight() {return minY;}
    @Override public int maxBuildHeight() {return maxY;}

    @Override public void setGoalAndPath(Goal goal) {ask(words(goal));}
    @Override public void setGoalAndPath(Goal goal, String dimension) {ask(words(goal) + " " + dimension);}
    private static String words(Goal goal) {
        return switch (goal) {
            case GoalBlock g -> text("goal block %d %d %d", g.x(), g.y(), g.z());
            case GoalNear g -> text("goal near %d %d %d %d", g.x(), g.y(), g.z(), g.distance());
            case GoalXZ g -> text("goal xz %d %d", g.x(), g.z());
        };
    }
    @Override public void cancelPath() {ask("cancel");}
    @Override public boolean isPathing() {return yes("pathing");}
    @Override public List<Pos> path() {
        var nodes = new ArrayList<Pos>();
        for (String s : ask("path")) {
            String[] v = s.split(",");
            nodes.add(new Pos(Integer.parseInt(v[0]), Integer.parseInt(v[1]), Integer.parseInt(v[2])));
        }
        return nodes;
    }
    @Override public List<String> pathEvents() {return List.of(ask("events"));}

    @Override public void force(Input input, boolean down) {ask("force " + input + (down ? " 1" : " 0"));}
    @Override public void clearForce() {ask("clear");}
    @Override public void look(float yaw, float pitch) {ask("look " + yaw + " " + pitch);}
    @Override public void select(int slot) {ask("select " + slot);}
    @Override public boolean startDestroy(Pos p, Face face) {return yes(text("dig start %d %d %d %s", p.x(), p.y(), p.z(), face));}
    @Override public boolean continueDestroy(Pos p, Face face) {return yes(text("dig continue %d %d %d %s", p.x(), p.y(), p.z(), face));}
    @Override public void stopDestroy() {ask("dig stop");}
    @Override public boolean use(Hand hand) {return yes("use " + hand);}
    @Override public boolean useOn(Hand hand, Hit h) {
        return yes("useon " + hand + text(" %d %d %d %s ", h.block().x(), h.block().y(), h.block().z(), h.face()) + h.x() + " " + h.y() + " " + h.z());
    }
    @Override public void releaseUse() {ask("release");}
    @Override public boolean click(int menu, int slot, int button, ClickType type) {return yes("click " + menu + " " + slot + " " + button + " " + type);}
    @Override public void closeMenu() {ask("close");}
    @Override public void tick() {ask("tick");player = null;}

    @Override public Map<String, Integer> waystones() {
        var links = new LinkedHashMap<String, Integer>();
        for (String s : ask("waystones")) {
            int cut = s.lastIndexOf(',');
            links.put(s.substring(0, cut), Integer.parseInt(s.substring(cut + 1)));
        }
        return links;
    }
    @Override public boolean travel(String waystone) {return yes("travel " + waystone);}

    @Override public void close() {
        try {
            out.write("quit\n");
            out.close();
            if (!process.waitFor(5, java.util.concurrent.TimeUnit.SECONDS)) process.destroyForcibly();
        } catch (IOException e) {
            process.destroyForcibly(); // it had already stopped
        } catch (InterruptedException e) {
            process.destroyForcibly();
            Thread.currentThread().interrupt();
        }
    }
}
