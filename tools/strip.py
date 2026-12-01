import bpy, sys, os, tempfile
argv = sys.argv[sys.argv.index("--")+1:]
blend, out, action = argv[0], argv[1], argv[2]
frames = [int(x) for x in argv[3].split(",")]
engine = argv[4] if len(argv) > 4 else "WORKBENCH"
bpy.ops.wm.open_mainfile(filepath=blend)
sc = bpy.context.scene
arm = [o for o in bpy.data.objects if o.type == "ARMATURE"][0]
act = [a for a in bpy.data.actions if a.name.endswith("|" + action)]
if not act:
    print("actions:", [a.name for a in bpy.data.actions]); sys.exit(1)
arm.animation_data.action = act[0]
if hasattr(arm.animation_data, "action_slot") and act[0].slots:
    arm.animation_data.action_slot = act[0].slots[0]
sc.render.engine = "BLENDER_WORKBENCH" if engine == "WORKBENCH" else "CYCLES"
if engine == "WORKBENCH":
    sc.display.shading.light = "STUDIO"
    sc.display.shading.color_type = "TEXTURE"
else:
    sc.cycles.samples = 8; sc.cycles.device = "CPU"
sc.render.resolution_x = 360; sc.render.resolution_y = 300
paths = []
for f in frames:
    sc.frame_set(f)
    p = os.path.join(tempfile.gettempdir(), "_strip_%d.png" % f)
    sc.render.filepath = p
    bpy.ops.render.render(write_still=True)
    paths.append(p)
from PIL import Image
ims = [Image.open(p) for p in paths]
W = sum(i.width for i in ims); H = ims[0].height
c = Image.new("RGB", (W, H)); x = 0
for i in ims: c.paste(i, (x, 0)); x += i.width
c.save(out)
print("ok", out)
