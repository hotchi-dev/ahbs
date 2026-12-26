package dev.hotchi.routesim;

import java.util.List;
import java.util.Map;

/**
 * Everything the bot's route code reads from the game and writes to it, one client
 * tick (50 ms) at a time. Route logic written against this interface does not
 * know whether it drives the simulator ({@link SimSession}) or the live client.
 *
 * <p>Method names follow Minecraft's client and the Baritone pathfinder, so moving
 * code over is a change of receiver. Reads show the state at the start of the tick. Writes
 * take effect when {@link #tick()} runs, and held inputs stay held until changed.
 */
public interface GameSession extends AutoCloseable {
    enum Input {MOVE_FORWARD, MOVE_BACK, MOVE_LEFT, MOVE_RIGHT, JUMP, SNEAK, SPRINT, CLICK_LEFT, CLICK_RIGHT}
    enum Face {DOWN, UP, NORTH, SOUTH, WEST, EAST}
    enum Hand {MAIN_HAND, OFF_HAND}

    record Pos(int x, int y, int z) {}
    /** The exact point clicked on a block, like BlockHitResult. */
    record Hit(Pos block, Face face, double x, double y, double z) {}

    /** The three goals the bot gives Baritone. */
    sealed interface Goal {}
    record GoalBlock(int x, int y, int z) implements Goal {}
    record GoalNear(int x, int y, int z, int distance) implements Goal {}
    record GoalXZ(int x, int z) implements Goal {}

    /** What the client knows about its own player. Position is the feet. */
    record Player(long tick, String dimension, double x, double y, double z, double vx, double vy, double vz,
                  float yaw, float pitch, float health, int food, float saturation, int air, int selectedSlot,
                  boolean onGround, boolean horizontalCollision, boolean inWater, boolean underWater,
                  boolean sprinting, boolean sneaking, boolean usingItem, boolean dead) {}
    /** Slots 0 to 8 are the hotbar, 9 to 35 the pack, 36 to 39 the armour from feet to head, 40 the off hand. */
    record Item(int slot, String id, int count, int damage) {}

    /** How a slot is clicked. The names and what they do are the game's. */
    enum ClickType {PICKUP, QUICK_MOVE, SWAP, CLONE, THROW, QUICK_CRAFT, PICKUP_ALL}
    /**
     * The open menu. Its slots are numbered as in the game's menu, not as in the
     * inventory: a workbench has its result in 0 and the grid in 1 to 9, a furnace
     * what is smelted in 0, the fuel in 1 and the result in 2. Data is what the
     * game tells the client about a furnace: burn time left, burn time of the
     * fuel, cooking progress and cooking time. The state id changes with every
     * change of a slot that the server makes.
     */
    record Menu(int id, String type, int stateId, List<Integer> data, List<Item> slots, Item carried) {}
    /** An item lying in the world. */
    record Drop(int entityId, String id, int count, double x, double y, double z, boolean onGround) {}

    // Reads.
    Player player();
    List<Item> inventory();
    /**
     * The player's own inventory, id 0 and type {@code minecraft:inventory}, unless
     * another menu is open. Use a workbench or a furnace to open it.
     */
    Menu menu();
    /** Items whose position is at most this far from the point on each axis. */
    List<Drop> drops(double x, double y, double z, double distance);
    /** True when the client has this block's chunk. An unloaded block must not be guessed. */
    boolean loaded(int x, int y, int z);
    /** A full state such as {@code minecraft:oak_door[facing=north,half=lower,open=false]}. */
    String block(int x, int y, int z);
    int minBuildHeight();
    int maxBuildHeight();

    // The planner, used the way the bot uses Baritone.
    void setGoalAndPath(Goal goal);
    /** The same for a goal in any dimension. The planner takes the Waystones it needs by itself. */
    void setGoalAndPath(Goal goal, String dimension);
    void cancelPath();
    boolean isPathing();
    /** Feet positions still ahead on the current path, or empty. */
    List<Pos> path();
    /** Events since the last call, such as CALC_FINISHED_NOW_EXECUTING, CALC_FAILED and AT_GOAL. */
    List<String> pathEvents();

    // Writes. The boolean ones return false when the game refuses the action.
    void force(Input input, boolean down);
    void clearForce();
    void look(float yaw, float pitch);
    void select(int slot);
    boolean startDestroy(Pos block, Face face);
    boolean continueDestroy(Pos block, Face face);
    void stopDestroy();
    boolean use(Hand hand);
    boolean useOn(Hand hand, Hit hit);
    void releaseUse();

    /**
     * Clicks a slot of the open menu, as handleInventoryMouseClick does. Crafting,
     * smelting, armour and moving stacks all work this way. Slot -999 is outside.
     * False when that menu is not open.
     */
    boolean click(int menu, int slot, int button, ClickType type);
    /** Closes the open menu. What lies in a crafting grid or on the pointer goes back or is dropped. */
    void closeMenu();

    /** Ends this client tick and waits for the next. The simulator does it as fast as it can. */
    void tick();

    /** Waystone travel is a mod action. Links maps a name to its activation ticks. */
    Map<String, Integer> waystones();
    boolean travel(String waystone);

    @Override void close();
}
