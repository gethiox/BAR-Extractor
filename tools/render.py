import bpy, sys, math
argv = sys.argv[sys.argv.index("--")+1:]
blend, out = argv[0], argv[1]
frame = int(argv[2]) if len(argv) > 2 else 1
engine = argv[3] if len(argv) > 3 else "CYCLES"
samples = int(argv[4]) if len(argv) > 4 else 24
bpy.ops.wm.open_mainfile(filepath=blend)
sc = bpy.context.scene
if engine == "CYCLES":
    sc.render.engine = "CYCLES"
    sc.cycles.samples = samples
    sc.cycles.device = "CPU"
    sc.cycles.use_denoising = False
else:
    sc.render.engine = "BLENDER_EEVEE"
sc.render.resolution_x = int(argv[5]) if len(argv) > 5 else 640
sc.render.resolution_y = int(argv[6]) if len(argv) > 6 else 480
sc.render.resolution_percentage = 100
sc.frame_set(frame)
sc.render.filepath = out
bpy.ops.render.render(write_still=True)
print("rendered", out)
