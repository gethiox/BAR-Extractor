import bpy, sys
argv = sys.argv[sys.argv.index("--")+1:]
blend, out, pct, samples = argv[0], argv[1], int(argv[2]), int(argv[3])
bpy.ops.wm.open_mainfile(filepath=blend)
sc = bpy.context.scene
sc.render.resolution_percentage = pct
sc.cycles.samples = samples
for k in argv[4:]:
    a, v = k.split("=")
    exec(a + " = " + v)
sc.frame_set(1)
sc.render.filepath = out
sc.render.image_settings.file_format = 'PNG'
bpy.ops.render.render(write_still=True)
print("rendered", out)
