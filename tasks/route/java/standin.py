"""A stand-in simulator for SessionTest: flat grass and a planner that walks east.

It proves the Java bridge works. It is not a reference solution, and it knows
nothing about Minecraft physics.
"""
import sys

tick, x, z, yaw, goal, held, events = 0, 0.5, 0.5, 0.0, None, set(), []
here = "minecraft:overworld"
ground = {"minecraft:overworld": "minecraft:grass_block[snowy=false]", "minecraft:the_nether": "minecraft:netherrack"}
seen, menu = "minecraft:overworld", False


def near(v):
    return abs(int(v[0]) - x) < 5


def answer(v):
    global tick, x, yaw, goal, seen, here, menu
    match v:
        case ["hello", _]:
            return "1 -64 320"
        case ["player"]:
            return f"{tick} {here} {x} 64 {z} 0 0 0 {yaw} 0 20 20 5 300 0 1 0 0 0 0 0 0 0"
        case ["inventory"]:
            return "0,minecraft:iron_pickaxe,1,0 1,minecraft:dirt,16,0"
        case ["menu"]:
            if menu:
                return "3 minecraft:furnace 7 1500,1600,40,200 minecraft:coal,2,0 0,minecraft:raw_iron,3,0 2,minecraft:iron_ingot,1,0"
            return "0 minecraft:inventory 1 - - 36,minecraft:iron_pickaxe,1,0 37,minecraft:dirt,16,0"
        case ["drops", *p]:
            return "91,minecraft:cobblestone,1,12.5,64,0.5,1" if abs(float(p[0]) - 12.5) <= float(p[3]) else ""
        case ["click", n, _, _, kind]:
            return str(int(int(n) == (3 if menu else 0) and kind.isupper()))
        case ["close"]:
            menu = False
        case ["loaded", a, *_]:
            return str(int(abs(int(a)) < 200))
        case ["block", _, y, _]:
            return ground[seen] if y == "63" else "minecraft:air"
        case ["dimension", name]:
            if name not in ground:
                return "0"
            seen = name
            return "1"
        case ["goal", kind, *n]:
            where = n.pop() if ":" in n[-1] else here
            if where not in ground:
                raise ValueError("no such dimension")
            goal = (int(n[0]), int(n[3]) if kind == "near" else 0)
            here = where  # a real planner walks to a Waystone first
        case ["cancel"]:
            goal = None
        case ["pathing"]:
            return str(int(goal is not None))
        case ["path"]:
            return " ".join(f"{i},64,0" for i in range(int(x) + 1, goal[0] + 1)) if goal else ""
        case ["events"]:
            out = " ".join(events)
            events.clear()
            return out
        case ["force", key, down]:
            (held.add if down == "1" else held.discard)(key)
        case ["clear"]:
            held.clear()
        case ["look", a, _]:
            yaw = float(a)
        case ["dig", "stop"] | ["select", _] | ["release"]:
            pass
        case ["dig", _, *p]:
            return str(int(near(p)))
        case ["useon", _, *p]:
            menu = menu or p[1] == "65"
            return str(int(near(p)))
        case ["use", _]:
            return "1"
        case ["waystones"]:
            return "ridge,40"
        case ["travel", name]:
            return str(int(name == "ridge"))
        case ["tick"]:
            tick += 1
            if "MOVE_FORWARD" in held and yaw == -90 or goal:
                x += 0.2158  # walking speed, blocks per tick
            if goal and abs(x - goal[0] - 0.5) <= max(goal[1], 0.2):
                goal = None
                events.append("AT_GOAL")
        case _:
            raise ValueError("unknown request")
    return ""


for line in sys.stdin:
    if line.strip() == "quit":
        break
    try:
        print(("ok " + answer(line.split())).strip(), flush=True)
    except (ValueError, IndexError) as e:
        print("error", e, flush=True)
