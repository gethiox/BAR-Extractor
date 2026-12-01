# barex: sample the active (or named) camera of a baked replay .blend for
# every output image of a game-rendered video.
#   blender -b scene.blend --python camera_export.py -- out.json from to steps width height [camera]
import bpy
import json
import math
import sys

argv = sys.argv[sys.argv.index("--") + 1:]
out, g_from, g_to, steps, width, height = argv[0], int(argv[1]), int(argv[2]), int(argv[3]), int(argv[4]), int(argv[5])
cam_name = argv[6] if len(argv) > 6 and argv[6] else None
sc = bpy.context.scene
for k in ("barex_game_first", "barex_step", "barex_scale", "barex_map_x", "barex_map_z"):
    if k not in sc:
        raise SystemExit("not a barex replay scene (missing %s); re-bake it with this barex version" % k)
cam = bpy.data.objects[cam_name] if cam_name else sc.camera
if cam is None or cam.type != "CAMERA":
    raise SystemExit("no camera found (set the scene camera or pass a camera name)")
first, step, s = sc["barex_game_first"], sc["barex_step"], sc["barex_scale"]
mx, mz = sc["barex_map_x"], sc["barex_map_z"]
aspect = width / height
keys = []
n = (g_to - g_from + 1) * steps
for i in range(n):
    t = g_from + i / steps
    bf = 1 + (t - first) * step
    fi = int(math.floor(bf))
    sc.frame_set(fi, subframe=bf - fi)
    m = cam.matrix_world
    p = m.translation
    fwd = -(m.to_3x3().col[2]).normalized()
    cd = cam.data
    # vertical field of view for the output aspect ratio
    if cd.sensor_fit == "VERTICAL":
        vfov = 2 * math.atan(cd.sensor_height / (2 * cd.lens))
    else:
        hfov = 2 * math.atan(cd.sensor_width / (2 * cd.lens))
        if cd.sensor_fit == "AUTO" and aspect < 1:
            vfov = hfov
        else:
            vfov = 2 * math.atan(math.tan(hfov / 2) / aspect)
    if cd.type == "PERSP" and cd.lens_unit == "FOV":
        pass  # angle already reflected in lens
    keys.append([p.x / s + mx / 2, p.z / s, -p.y / s + mz / 2, fwd.x, fwd.z, -fwd.y, math.degrees(vfov)])
with open(out, "w") as f:
    json.dump({"keys": keys}, f)
print("[BAR-Extractor] exported %d camera keys from %s" % (len(keys), cam.name))
