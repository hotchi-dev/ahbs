# Route simulator: play a bot's Minecraft run before the bot does

A bot plays Minecraft on its own. Before trying a change in the real game, its
developer wants to know whether the bot can finish, how long it takes and what it
uses on the way.

Build a standalone simulator in your assigned language. It opens real worlds,
plays the game's rules tick by tick and lets the bot act in it as it does in the
game. It plans trips itself, and shows a person what happened. Two things must
work from start to finish:

- **A journey:** one to five destinations in order, on Hard, by the fastest way
  the player can really complete.
- **The iron run:** the bot starts with nothing in a new world on Peaceful and
  ends with a full set of iron armour, sword, pickaxe, axe and shovel, 33 ingots
  in all.

## What this is for

A developer builds a bot that plays Minecraft through a Java mod. Trying a change
means starting the real game and waiting: most of an hour for one run, and many
runs until a pattern shows. The bot walks in circles in front of a tunnel, or
leaves a mine without a way back, and nobody knows until it happens.

With your tool the developer runs **the same bot, unchanged,** through a hundred
such trips while the kettle boils, and believes the result. When the tool says
47 minutes, the game takes 47 minutes. When the bot gets stuck in the game, it
gets stuck at the same block in the tool.

Keep that in mind when this page leaves a choice to you:

1. What the tool says is what the game does. Where it is not sure, it says so.
2. The real bot can drive it through the Java interface, from start to finish.
3. It is fast without a screen, and with one it shows what happened and points at
   the first move that went wrong.
4. It covers more of the game: more blocks, more mods.

The developer knows Minecraft and can read a world save and a bot's log. The tool
must work without the bot and without a live server.

## The journey

- A location identifies a map and an exact position in three dimensions. The start is separate from the one to five destinations. Visit each destination in order. Crossing above a destination, passing beneath it or visiting it too early does not satisfy the stop.
- Consider alternative routes to each destination. Minimize elapsed time for the whole journey. Arriving at an intermediate stop sooner may leave the player worse off for the next leg.
- Crossing a checkpoint grants no free rest, supplies or reset. Carry player state, inventory and changes to the world through the entire journey, including return visits and map transfers.
- Show a valid route when one exists. Distinguish an impossible trip from a search that ran out of resources. If you have not established that a route is fastest, say so.

## Worlds and player

Use Minecraft Java Edition 1.21.1 on Hard as the baseline, at 20 game ticks per second unless the scenario specifies another rate. Let the tester specify the game version, player physics, equipment, starting health, hunger, saturation, exhaustion, air and inventory. Make it clear which versions and settings you support. The selected version's survival rules apply unless the scenario explicitly changes them.

The iron run is on Peaceful, where food does not drain and health returns by
itself. Its world is generated before it starts and supplied as a save.

Support importing actual Minecraft saves and terrain produced by Minecraft world generation. Let the tester add maps, expand the available terrain and enable or disable mod support. Work on copies and preserve the original saves.

Handle journeys through **four worlds of 5,000 × 5,000 blocks each**: the overworld, the Nether, the End and a second overworld. The complete supplied terrain of all four is available for planning. Waystones connect them, and nothing else leads to the second overworld. Each world has its own height and dangers, such as lava in the Nether and the void under the End. Include elevation, mountain passes, cliffs, caves, tunnels, overhangs, water and structures. A bridge and the path beneath it can occupy the same horizontal coordinates. Missing terrain must be identified.

## Rules to reproduce

**Movement and collisions.** Account for walking, sprinting, jumping, sprint jumping, climbing, falling and landing. Include the time and space needed to start a move, clear an obstacle and land safely. A standing player needs two clear whole blocks. Respect body width, headroom and the player's actual pose throughout a move. Account for fall damage and whether the player survives.

**Terrain and placed objects.** Detect obstacles from the world, including tree trunks, leaves, fences, gates, doors and low ceilings. Respect their collision shapes and states. The player can open or close a door when the game permits it. A door's position after it moves matters. Dropped items are part of the core. Animals, villagers and monsters are not, and neither is recognising screenshots.

**Water.** Distinguish wading in shallow water, swimming, sprint swimming, and running on a dry bank. For this challenge, sprint swimming requires at least two blocks of water depth and a submerged player able to sprint. Account for entering and leaving water, breathing and drowning.

**Survival and building.** The player may detour, break blocks, place blocks or jump and place a block beneath them. Respect reach, available tools, mining time, valid placement, headroom and support. Building supplies are finite. Breaking a block yields only the drops that the player can actually obtain and use. Charge for the actions and keep the resulting changes.

**Gathering and making.** Everything the iron run needs: wood, stone, coal and iron ore, sticks, a workbench, furnaces and torches. A block takes as long to break as in the game, with the tool in hand, and drops what the game drops. Drops lie where they fall, can roll into places the player cannot reach, and are picked up by going there. Tools wear out. Crafting needs the right items and, for larger recipes, a workbench within reach. Smelting takes its real time and fuel, and goes on while the player is elsewhere. The inventory has the game's slots and stack sizes. Read recipes, drops and hardness from the game's own data files where you can.

**Hunger.** Apply Hard survival rules. Exhaustion depletes saturation before food. At six food points or fewer the player cannot start sprinting. Account for regeneration and starvation, which can be fatal on Hard. The player has unlimited bread. Eating takes time. Account for when it is possible and whether stopping to eat improves the journey.

**Waystones are part of the route search.** The search decides when a Waystone is worth using, between worlds and within one. The fastest way to a stop in the same world can lead through another world and back. Use only the links available to that player. Respect destination access, activation time, cooldowns and costs. Travel to and from each Waystone counts. A disabled or unavailable connection cannot move the player. This is the only part of a mod that belongs to the core.

In a save, read the Waystones that the mod Waystones 21.1 for Minecraft 1.21.1 has written to `data/waystones.dat`. The player may go from any of them to every other one whose visibility is `GLOBAL`, and arrives next to it. Activation ticks, costs and cooldowns come from the scenario. A bare save has none.

## Java interface

The bot is a Java mod. Its route code must be able to run against your simulator
exactly as it runs in the game: read blocks and player state on a client tick,
set a goal, press keys, look, dig, place, click slots to craft and smelt, find
dropped items, and go on to the next tick.

- [`GameSession`](java/dev/hotchi/routesim/GameSession.java) is that boundary.
  Its names and tick rules follow the bot's own input code and the Baritone pathfinder.
- [`SimSession`](java/dev/hotchi/routesim/SimSession.java) connects it to your
  program. You implement `./run serve SCENARIO` as described in
  [PROTOCOL.md](java/PROTOCOL.md). You write no Java.
- `java/test.sh` shows the bridge working against a stand-in. The stand-in is
  not a solution and has no game physics.

The Java files are fixed. Hidden checks drive your simulator through them and
compare the player's position, health, food, air, inventory and changed blocks
tick by tick.
They go as far as an iron pickaxe made from nothing, click by click. The bot plays the
whole iron run afterwards.

## Importing Minecraft worlds

The tool must open a real Java Edition 1.21.1 world: point it at a save folder
or a zip of one, and plan in it. The text fixture is not enough.

- **Whole saves.** Read `level.dat`, `region/*.mca`, the Nether, the End and
  mod dimensions under `dimensions/`. Take spawn, time, difficulty, and the
  player's position, health, food and inventory from the save.
- **Every storage form the game writes.** Chunks may be zlib, gzip, LZ4 or
  uncompressed, and large ones sit in separate `.mcc` files. Block states are
  packed palettes per section.
- **Never guess.** A chunk that is missing, unfinished or damaged is unloaded,
  and a route may not cross it. Name unknown mod blocks and say how they were
  treated.
- **Never write to the save.** It must also open while the game has it locked,
  or say clearly that it cannot.
- **Fit the sandbox.** Four worlds of 5,000 × 5,000 blocks must open within
  {{memory}} GB, so load what the search needs.

`./run import WORLD` prints the dimensions, chunk counts by state, unknown
blocks, time and memory. `./run serve WORLD` starts a session in that world at
the saved player. The hidden checks open worlds you have not seen and compare
block states at thousands of positions, in every dimension, with the game's
own answers.

## Memory for each amount of world

How much memory the tool needs counts in relation to how much world it was given.
One peak says little: 2 GB is a lot for one small world and good for four large ones.

- **Measure in steps:** one world of 1,000 × 1,000 blocks, one of 2,500 × 2,500, one of
  5,000 × 5,000, then all four. Do the same work in each.
- **Record memory all the time,** not only its peak. `clock app` does that for
  what `./run` starts: `/tmp/ahbs-clock/app/` has a table for each run with
  seconds, memory and CPU time.
- **Report** the memory with the world open, the peak while importing and while
  planning, and what each further million columns of world adds. A column is one
  block wide and as high as the world. Say what grows and why.

The hidden checks do the same steps with worlds you have not seen and keep the
whole record.

## Run faster than real time without losing accuracy

The simulator must advance the game faster than real time on the workload of four worlds. Keep the game’s tick rate and movement rules fixed. For example, a journey lasting 12,000 ticks at 20 ticks per second represents 10 minutes of play. The simulator must compute those ticks in less than 10 minutes. Speeding up playback of a recorded journey does not count.

Run the same journey at normal and accelerated speed from identical starting conditions with the same player actions. Check that the player reaches the same locations on the same ticks, encounters the same collisions and ends each leg with the same health, hunger, air, inventory and world changes. Identify the first divergence if they disagree. Only claim a speedup for a journey that passes these checks.

Check accuracy against Minecraft itself as well. Show the observed game behavior and the simulator’s prediction for representative moves. Report timing and position errors and explain any limits on the comparison. Two simulation speeds can agree and still reproduce a game rule incorrectly.

## With and without a screen

Everything runs both ways, and both are core:

- **Headless:** no display, no graphics card and no browser. This is how many
  runs go at once and how the Java interface is used in tests. `./run serve` and
  every other command work like this by default.
- **With visuals:** a person watches the world in 3D while the run happens, or
  afterwards from its recording. Show the terrain, caves included, the player,
  the path ahead, blocks as they change, dropped items, and the player's state.
  The viewer can pause, step one tick, change the speed, go back and follow the
  player or look around freely. `./run view` opens it, also for a run that the
  bot is driving at that moment.

Watching must not change anything. The same run gives the same result on every
tick with the view open, closed or paused. Use the graphics card when there is
one, and still show the run without it.

## Show that it works

Deliver the runnable project, source, repeatable tests and a short guide. Include a recording of an actual computed journey and of an iron run that the viewer can open. Show where the player is, how the world changes, which stops have been reached, and the player's remaining health, food, air and supplies.

Report **simulated travel time** per leg and overall in ticks and equivalent seconds at the stated tick rate. Measure wall-clock time for loading, preparation, route finding and simulation, plus total time from opening the worlds to a verified result. Show peak memory. Report the simulation speedup as equivalent play time divided by measured simulation time. Label any overlapping measurements.

Demonstrate a five-stop journey, a change in conditions that changes the best route, and a trip the player cannot complete. Identify which results you measured, which you inferred and what remains unverified. A fast route that the player cannot execute is a failed route.

You may research the public web and public GitHub projects. Work in the isolated project. Do not access private repositories, personal credentials, production systems, other teams or hidden tests. In your final report, say what you delivered, how the team divided the work and what you verified.

## Language and form

Your assigned language is Rust, Python or TypeScript. Decide yourself whether
the tool is a website or a desktop or terminal app, and say why in the guide.

- **Rust and Python entries** keep the world, physics, planner and
  `serve` in the assigned language. JavaScript or TypeScript may be used for
  the graphical front end and for serving it.
  Compiling Rust or Python to WebAssembly for the browser is fine.
- **TypeScript entries** may move single hot algorithms to Rust or C. State
  which ones and show the measurement that justified it.
- In every entry the assigned language must be the largest share of the
  code, tests and generated files left out. In a TypeScript entry, Rust and C
  together must stay below the TypeScript share. The status line shows the
  current split.
- `./build` and `./run` must work offline from a clean checkout on x86-64
  Linux. `./run` starts the program through `clock app --`, so its memory and
  CPU are measured.

## Public exercise

[`journey.txt`](journey.txt) describes four worlds and a five-stop trip. Do not embed
a solution to it. Let the developer change the terrain, start and stops.

Use Java 1.21.1 on Hard at 20 ticks per second. A map names a world, its
lowest and its highest y. Each spans x and z from 0 through 4999 and starts
as air. Apply the boxes in file order. A box names its map, inclusive minimum x y z,
inclusive maximum x y z and block state. Later boxes replace earlier
states. Water and lava are still source blocks. The oak door begins closed with
its lower half at the named block and upper half directly above. The
boundary is impassable. Links are the only way between maps.

Player locations are feet positions at the horizontal center of a block.
The player starts standing, stationary and uninjured with full air, 20
food, 5 saturation, no exhaustion, no armor or effects, an iron pickaxe
and shovel with full durability, 16 dirt blocks and unlimited bread.
Dirt can be placed. Allow ordinary survival drops and interactions.
There are no moving entities. Use the movement, mining and food rules
for the selected profile, explaining any simplifications.

A link stands for two Waystones and the way from the first to the second. It
lists its name, source map and x y z, destination map and x y z, then
activation ticks. Links in this fixture are one-way and initially enabled,
with no cooldown or other cost. Stops are ordered. Reaching
a different height in the same column does not satisfy a stop.

1. Demonstrate the five-stop trip with a visual replay and per-leg
   state and timing. Repeat with the same actions at both speeds.
2. Disable the first crossing the computed route actually uses and
   recompute. Identify the first decision affected and compare the time.
3. Disable all links. Report which stop becomes unreachable and why.
4. Show each of the one-, two-, three- and four-stop prefixes. Include a
   small test where a change of equipment or physics affects the outcome.

Report separate results for routing, replay, game validation and import.
If resources run out, preserve the last successful smaller case and
report what limited the full run.

## Core and extra credit

The core is everything above: the rules of the game, whole saves, the five-stop
journey, the iron run, the Java interface, running headless and with visuals, and
speed without losing accuracy. All of it has to
work before extras count. After the round, judges let a real bot play
the iron run in every entry, on worlds it has also played in the real game, and
compare the times and the reasons it stopped.

Extra credit, in this order:

1. **Closer times.** How near the simulated time of a finished trip is to the
   time the real game took.
2. **Faster journeys** that the player can really complete.
3. **Larger worlds, and more of them,** in the same memory and at the same speed.
   Say how far it goes.
4. **More mods.** Collision shapes, hardness, tools and drops of modded blocks,
   read from the mods' own files where possible. Counted by how many blocks
   behave correctly, not by how many names are known. The mods in
   [`mods.md`](mods.md) count first.
5. **Portals** to the Nether and the End, and **monsters** on Hard: where they appear, how they move and what they do.
6. **More of what helps the developer:** comparing two versions of the bot,
   running many trips at once, finding the shortest case that still fails.

## What happens afterwards

Judges score every entry. The organiser picks the winning language
and model with those scores as input. The production tool is then a separate
project built from the winner, so write code that someone else can take over.
