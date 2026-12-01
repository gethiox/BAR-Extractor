# blender -b --python replaycheck.py -- baked.blend expected.json
import bpy, json, sys
argv = sys.argv[sys.argv.index("--") + 1:]
bpy.ops.wm.open_mainfile(filepath=argv[0])
exp = json.load(open(argv[1]))
sc = bpy.context.scene
errs = []
miss = 0
for s in sorted(exp, key=lambda s: s["frame"]):
    o = bpy.data.objects.get(s["unit"])
    if o is None or s["bone"] not in o.pose.bones:
        miss += 1
        continue
    sc.frame_set(int(s["frame"]))
    p = o.matrix_world @ o.pose.bones[s["bone"]].head
    e = sum((p[i] - s["pos"][i]) ** 2 for i in range(3)) ** 0.5
    errs.append((e, s["unit"], s["bone"], s["frame"]))
errs.sort(reverse=True)
print("CHECK samples", len(errs), "missing", miss)
if errs:
    print("CHECK max error %.4f BU, mean %.5f BU" % (errs[0][0], sum(e[0] for e in errs) / len(errs)))
    for e in errs[:5]:
        print("CHECK worst", e)
