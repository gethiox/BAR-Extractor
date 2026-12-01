import bpy, sys, json
argv = sys.argv[sys.argv.index("--")+1:]
blend, action, frame, ref = argv[0], argv[1], int(argv[2]), json.load(open(argv[3]))
bpy.ops.wm.open_mainfile(filepath=blend)
arm = [o for o in bpy.data.objects if o.type == "ARMATURE"][0]
act = [a for a in bpy.data.actions if a.name.endswith("|" + action)][0]
arm.animation_data.action = act
if hasattr(arm.animation_data, "action_slot") and act.slots:
    arm.animation_data.action_slot = act.slots[0]
bpy.context.scene.frame_set(frame)
mesh = [o for o in bpy.data.objects if o.type == "MESH" and o.parent == arm][0]
dg = bpy.context.evaluated_depsgraph_get()
ev = mesh.evaluated_get(dg)
me = ev.to_mesh()
mw = ev.matrix_world
errs = []
for k, v in ref.items():
    co = mw @ me.vertices[int(k)].co
    d = max(abs(co[i] - v[i]) for i in range(3))
    errs.append((d, k))
errs.sort(reverse=True)
bad = [e for e in errs if e[0] > 1e-3]
print("checked", len(errs), "max err %.6f" % errs[0][0], "bad", len(bad), bad[:5])
