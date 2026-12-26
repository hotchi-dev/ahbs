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
| `inventory` | one `slot,id,count,damage` per stack. 36 to 39 are worn, from feet to head, 40 is the off hand |
| `menu` | the open menu: id, type, state id, data joined by commas or `-`, the stack on the pointer as `id,count,damage` or `-`, then one `slot,id,count,damage` per filled slot. `0 minecraft:inventory` when no other is open |
| `drops X Y Z DISTANCE` | one `entity,id,count,x,y,z,onground` per item lying within this distance on each axis |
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
| `click MENU SLOT BUTTON TYPE` | boolean. A click in the open menu, with the game's types: `PICKUP`, `QUICK_MOVE`, `SWAP`, `THROW` and so on |
| `close` | nothing. Closes the open menu |
| `waystones` | one `name,activation_ticks` per link the player may use here |
| `travel NAME` | boolean |
| `tick` | nothing, after the world has advanced one tick |
| `quit` | no answer. Exit with status 0 |

With a goal set, your planner drives the player on every tick, as Baritone
does in the game. It uses Waystones by itself where that is faster, and has to
when the goal is in another dimension. Inputs from `force`, `look` and `dig` replace the planner's
for as long as they are held, which is how the bot's reflexes interrupt a walk.
With no goal, only the Java side moves the player.

`useon` on a workbench or a furnace opens its menu, which is there after the next
tick. Slots have the numbers of the game's menus. The player's own menu has the
result of its small grid in 0, the grid in 1 to 4, armour from head to feet in 5 to
8, the pack in 9 to 35, the hotbar in 36 to 44 and the off hand in 45. A workbench
has the result in 0, the grid in 1 to 9, then the pack and the hotbar. A furnace
has what is smelted in 0, the fuel in 1 and the result in 2, then the pack and the
hotbar. Recipes, smelting and burn times are those in the game's data files.

The Java files are fixed. The hidden checks call them, so a program that only
works through its own command line does not pass.
