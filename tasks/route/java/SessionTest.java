import dev.hotchi.routesim.GameSession;
import dev.hotchi.routesim.GameSession.*;
import dev.hotchi.routesim.SimSession;
import java.util.List;

/** Drives a session the way the bot does. Run by test.sh against a stand-in simulator. */
class SessionTest {
    static void check(boolean ok, String what) {if (!ok) throw new AssertionError(what);}

    /** The bot's walk: set the goal, then look at the player and the path once per tick. */
    static int walk(GameSession game, Goal goal, int limit) {
        game.setGoalAndPath(goal);
        for (int t = 0; t < limit; t++) {
            if (game.pathEvents().contains("AT_GOAL")) return t;
            game.tick();
        }
        return -1;
    }

    public static void main(String[] command) throws Exception {
        try (var game = new SimSession(List.of(command))) {
            check(game.minBuildHeight() == -64 && game.maxBuildHeight() == 320, "build heights");
            var start = game.player();
            check(start.tick() == 0 && start.dimension().equals("minecraft:overworld") && start.onGround() && !start.dead(), "start: " + start);
            check(game.block(0, 63, 0).equals("minecraft:grass_block[snowy=false]"), "block state");
            check(game.loaded(0, 64, 0) && !game.loaded(9999, 64, 0), "loaded chunks");
            check(game.inventory().equals(List.of(new Item(0, "minecraft:iron_pickaxe", 1, 0), new Item(1, "minecraft:dirt", 16, 0))), "inventory");

            check(game.inspect("minecraft:the_nether") && game.block(0, 63, 0).equals("minecraft:netherrack"), "nether blocks");
            check(game.player().dimension().equals("minecraft:overworld"), "inspecting moved the player");
            check(!game.inspect("minecraft:nowhere") && game.inspect("minecraft:overworld"), "dimensions");

            // Inputs written by the caller move the player only when the tick ends.
            game.look(-90, 0);
            game.force(Input.MOVE_FORWARD, true);
            check(game.player().x() == start.x(), "moved before the tick");
            game.tick();
            check(game.player().x() > start.x() && game.player().tick() == 1, "did not move east");
            game.clearForce();

            int ticks = walk(game, new GoalNear(10, 64, 0, 1), 200);
            check(ticks > 0 && Math.abs(game.player().x() - 10.5) <= 1.5, "goal not reached: " + game.player());
            check(game.path().isEmpty() && !game.isPathing(), "still pathing");
            check(walk(game, new GoalXZ(5000, 0), 20) == -1, "reached an impossible goal");
            game.cancelPath();

            check(game.startDestroy(new Pos(11, 63, 0), Face.UP), "dig in reach");
            check(!game.startDestroy(new Pos(90, 63, 0), Face.UP), "dig out of reach was allowed");
            check(game.useOn(Hand.MAIN_HAND, new Hit(new Pos(11, 63, 0), Face.UP, 11.5, 64, 0.5)), "use in reach");
            check(game.drops(12, 64, 0, 2).equals(List.of(new Drop(91, "minecraft:cobblestone", 1, 12.5, 64, 0.5, true))) && game.drops(40, 64, 0, 2).isEmpty(), "drops");
            var own = game.menu();
            check(own.id() == 0 && own.carried() == null && own.data().isEmpty() && own.slots().get(1).equals(new Item(37, "minecraft:dirt", 16, 0)), "own menu: " + own);
            check(game.useOn(Hand.MAIN_HAND, new Hit(new Pos(11, 65, 0), Face.WEST, 11, 65.5, 0.5)), "open the furnace");
            game.tick();
            var oven = game.menu();
            check(oven.type().equals("minecraft:furnace") && oven.data().equals(List.of(1500, 1600, 40, 200)) && oven.carried().id().equals("minecraft:coal") && oven.slots().size() == 2, "furnace: " + oven);
            check(game.click(oven.id(), 2, 0, ClickType.QUICK_MOVE) && !game.click(9, 2, 0, ClickType.PICKUP), "clicks");
            game.closeMenu();
            check(game.menu().id() == 0, "the furnace is still open");

            check(game.waystones().equals(java.util.Map.of("ridge", 40)) && !game.travel("nowhere"), "waystones");

            game.setGoalAndPath(new GoalNear(40, 64, 0, 1), "minecraft:the_nether");
            for (int i = 0; i < 400 && !game.pathEvents().contains("AT_GOAL"); i++) game.tick();
            check(game.player().dimension().equals("minecraft:the_nether"), "a goal in another dimension");
            game.setGoalAndPath(new GoalNear(70, 64, 0, 1), "minecraft:overworld");
            for (int i = 0; i < 400 && !game.pathEvents().contains("AT_GOAL"); i++) game.tick();
            check(game.player().dimension().equals("minecraft:overworld"), "the way back");

            long before = System.nanoTime();
            for (int i = 0; i < 20_000; i++) {game.tick();game.player();}
            double seconds = (System.nanoTime() - before) / 1e9;
            System.out.printf("bridge cost: %.0f microseconds per tick%n", seconds / 20_000 * 1e6);
            check(seconds < 100, "the bridge alone is slower than ten times real time");
        }
        try {
            new SimSession(List.of("sh", "-c", "read a; echo ok 2 0 0")).close();
            throw new AssertionError("accepted another protocol version");
        } catch (java.io.IOException expected) {}
        try (var broken = new SimSession(List.of("sh", "-c", "read a; echo ok 1 0 0; read b; echo error no such block"))) {
            broken.block(1, 2, 3);
            throw new AssertionError("an error answer was ignored");
        } catch (IllegalStateException expected) {
            check(expected.getMessage().contains("no such block"), expected.getMessage());
        }
        System.out.println("session tests passed");
    }
}
