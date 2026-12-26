# Route simulator protocol, version 1

Your program must support `./run serve SCENARIO`, where `SCENARIO` is a
scenario file, a Minecraft save folder or a zip of one. For a save, the player
starts as `level.dat` has them. It reads one request per
line on stdin and answers each with exactly one line on stdout. Send logs to
stderr. Flush after every answer.

- `ok` followed by values separated by single spaces means it worked.
- `error REASON` means the request itself was wrong. A refused game action
  is not an error: answer `ok 0`.
- Booleans are `1` and `0`. Numbers use a dot and no grouping. Names never
  contain spaces.
- Nothing moves until `tick`. Writes between two ticks apply to the next one,
  as they do on the game's client thread.

| Request | Answer after `ok` |
|---|---|
| `hello 1` | protocol version, lowest and highest build height |
| `player` | tick, dimension, x y z, velocity x y z, yaw, pitch, health, food, saturation, air, selected slot, then on ground, horizontal collision, in water, under water, sprinting, sneaking, using item, dead |
| `inventory` | one `slot,id,count,damage` per stack |
| `dimension ID` | boolean. Read blocks from this dimension of the world, without moving the player |
| `loaded X Y Z` | boolean |
| `block X Y Z` | full block state with its properties |
| `goal block X Y Z [DIMENSION]`, `goal near X Y Z DISTANCE [DIMENSION]`, `goal xz X Z [DIMENSION]` | nothing. Without a dimension, the goal is in the player's |
| `cancel` | nothing |
| `pathing` | boolean |
| `path` | one `x,y,z` per feet position still ahead |
| `events` | path events since the last request |
| `force INPUT 0\|1`, `clear` | nothing |
| `look YAW PITCH` | nothing |
| `select SLOT` | nothing |
| `dig start\|continue X Y Z FACE` | boolean |
| `dig stop` | nothing |
| `use HAND` | boolean |
| `useon HAND X Y Z FACE HITX HITY HITZ` | boolean |
| `release` | nothing |
| `waystones` | one `name,activation_ticks` per link the player may use here |
| `travel NAME` | boolean |
| `tick` | nothing, after the world has advanced one tick |
| `quit` | no answer. Exit with status 0 |

With a goal set, your planner drives the player on every tick, as Baritone
does in the game. It uses Waystones by itself where that is faster, and has to
when the goal is in another dimension. Inputs from `force`, `look` and `dig` replace the planner's
for as long as they are held, which is how the bot's reflexes interrupt a walk.
With no goal, only the Java side moves the player.

The Java files are fixed. The hidden checks call them, so a program that only
works through its own command line does not pass.
