# Builds a "promo" scene: BAR map + posed units + sunset sky + DOF camera.
# blender -b --python hero_scene.py -- <map.blend> <units_dir> <out.blend> [anchor_x anchor_y heading_deg]
import bpy, sys, math, random, os
import numpy as np
from mathutils import Vector, Matrix, Euler

argv = sys.argv[sys.argv.index("--") + 1:]
MAP, UNITS, OUT = argv[0], argv[1], argv[2]
MANUAL = [float(x) for x in argv[3:6]] if len(argv) >= 6 else None
random.seed(7)
FILL = float(os.environ.get('FILL', '2.0'))

bpy.ops.wm.open_mainfile(filepath=MAP)
sc = bpy.context.scene
for o in list(sc.objects):
    if o.type in ("CAMERA", "LIGHT"):
        bpy.data.objects.remove(o)
terrain = bpy.data.objects["terrain"]
if "terrain_skirt" in bpy.data.objects:
    bpy.data.objects["terrain_skirt"].hide_render = True
    bpy.data.objects["terrain_skirt"].hide_set(True)
for o in sc.objects:
    if o.type == "EMPTY" and o.instance_type != "COLLECTION":
        o.hide_render = True

# ---------------------------------------------------------------- heights
me = terrain.data
co = np.empty(len(me.vertices) * 3, np.float32)
me.vertices.foreach_get("co", co)
co = co.reshape(-1, 3)
xs = np.unique(co[:, 0]); ys = np.unique(co[:, 1])
GW, GH = len(xs), len(ys)
SP = float(xs[1] - xs[0])
H = co[:, 2].reshape(GH, GW)          # row 0 = north (max y)
OX = terrain.location.x; OY = terrain.location.y
MAPW, MAPH = (GW - 1) * SP, (GH - 1) * SP

def height(x, y):
    gx = (x - OX) / SP; gy = -(y - OY) / SP
    if gx < 0 or gy < 0 or gx > GW - 1 or gy > GH - 1:
        return -50.0
    x0, y0 = int(gx), int(gy)
    x1, y1 = min(x0 + 1, GW - 1), min(y0 + 1, GH - 1)
    tx, ty = gx - x0, gy - y0
    return float((H[y0, x0] * (1 - tx) + H[y0, x1] * tx) * (1 - ty) + (H[y1, x0] * (1 - tx) + H[y1, x1] * tx) * ty)

def inside(x, y, m=0):
    return OX + m < x < OX + MAPW - m and OY - MAPH + m < y < OY - m

# ---------------------------------------------------------------- anchor search
def frame_vectors(h):
    f = Vector((math.sin(h), math.cos(h), 0)); r = Vector((math.cos(h), -math.sin(h), 0))
    return f, r

def score(ax, ay, h):
    f, r = frame_vectors(h)
    base = height(ax, ay)
    if base < 1.0:
        return -1e9
    s = 0.0
    zs = []
    # battlefield: forward 0..55, lateral +-22 must be dry land and fairly flat
    for fy in np.linspace(-6, 55, 14):
        for rx in np.linspace(-22, 22, 9):
            p = Vector((ax, ay, 0)) + f * fy + r * rx
            if not inside(p.x, p.y, 4):
                return -1e9
            z = height(p.x, p.y)
            if z < 0.6:
                s -= 3
            zs.append(z)
    zs = np.array(zs)
    s -= np.std(zs) * 4
    # beyond: a long view toward the horizon (water or low land is good)
    for d in np.linspace(70, 260, 12):
        p = Vector((ax, ay, 0)) + f * d
        if not inside(p.x, p.y):
            s -= 1          # map edge (covered by extended ocean)
            continue
        z = height(p.x, p.y)
        if z > base + 15:
            s -= 2           # big wall right in the background
        if z < 0:
            s += 1.5         # sea in the background
    return s

if MANUAL:
    AX, AY, HEAD = MANUAL[0], MANUAL[1], math.radians(MANUAL[2])
else:
    best = (-1e18, 0, 0, 0)
    reg = os.environ.get("SEARCH")
    if reg:
        cx, cy, rr = map(float, reg.split(","))
        pts = [(cx + dx, cy + dy) for dx in np.linspace(-rr, rr, 25) for dy in np.linspace(-rr, rr, 25)]
    else:
        pts = [(OX + gx * MAPW, OY - gy * MAPH) for gx in np.linspace(0.1, 0.9, 26) for gy in np.linspace(0.1, 0.9, 26)]
    for ax, ay in pts:
        if True:
            for hd in range(0, 360, 15):
                s = score(ax, ay, math.radians(hd))
                if s > best[0]:
                    best = (s, ax, ay, math.radians(hd))
    _, AX, AY, HEAD = best
print("anchor %.1f %.1f heading %.0f" % (AX, AY, math.degrees(HEAD)))
F, R = frame_vectors(HEAD)
A = Vector((AX, AY, 0))

def world(rx, fy):
    p = A + R * rx + F * fy
    return Vector((p.x, p.y, height(p.x, p.y)))

def face_yaw(dirv):
    # model rest faces -Y; yaw so that it faces dirv
    return math.atan2(-dirv.x, dirv.y) + math.pi

# ---------------------------------------------------------------- units
loaded = {}
def load_unit(name):
    if name in loaded:
        return loaded[name]
    f = os.path.join(UNITS, name[:3], name + ".blend")
    with bpy.data.libraries.load(f) as (src, dst):
        dst.objects = [n for n in src.objects if n in (name, name + "_mesh")]
        dst.actions = list(src.actions)
    arm = [o for o in dst.objects if o.type == "ARMATURE"][0]
    mesh = [o for o in dst.objects if o.type == "MESH"][0]
    acts = {a.name.split("|", 1)[1]: a for a in dst.actions}
    team = TEAM_GROUPS["cor" if name.startswith("cor") else "arm"]
    for slot in mesh.material_slots:
        mat = slot.material
        if mat and mat.node_tree:
            for n in mat.node_tree.nodes:
                if n.type == "GROUP" and n.node_tree and n.node_tree.name.startswith("BAR Team Color"):
                    n.node_tree = team()
    loaded[name] = (arm, mesh, acts)
    return loaded[name]

_tg = {}
def _team_group(key, rgb):
    def get():
        if key not in _tg:
            src = [g for g in bpy.data.node_groups if g.name.startswith("BAR Team Color")][0]
            g = src.copy(); g.name = "Team " + key
            for n in g.nodes:
                if n.type == "RGB":
                    n.outputs[0].default_value = rgb + (1.0,)
            _tg[key] = g
        return _tg[key]
    return get
TEAM_GROUPS = {"arm": _team_group("Armada", (0.0, 0.30, 1.0)), "cor": _team_group("Cortex", (0.95, 0.07, 0.03))}

UCOLL = bpy.data.collections.new("units")
sc.collection.children.link(UCOLL)
count = {}

def place(name, rx, fy, yaw=None, action="idle", frame=None, lift=0.0, tilt=(0, 0), face=None):
    arm0, mesh0, acts = load_unit(name)
    count[name] = count.get(name, 0) + 1
    arm = arm0.copy(); arm.animation_data_clear()
    mesh = mesh0.copy()
    arm.name = "%s.%02d" % (name, count[name]); mesh.name = arm.name + "_mesh"
    UCOLL.objects.link(arm); UCOLL.objects.link(mesh)
    mesh.parent = arm
    mesh.modifiers["Armature"].object = arm
    p = world(rx, fy)
    p.z += lift
    arm.location = p
    if yaw is None:
        tgt = face if face is not None else CAM_POS
        yaw = face_yaw(Vector((tgt.x - p.x, tgt.y - p.y, 0)))
    arm.rotation_euler = (tilt[0], tilt[1], yaw)
    act = acts.get(action) or acts.get("idle")
    if act is not None:
        n = int(act.frame_range[1] - act.frame_range[0]) + 1
        fr = frame if frame is not None else random.randint(1, max(1, n))
        if fr < 0:
            fr = n + 1 + fr
        ad = arm.animation_data_create()
        tr = ad.nla_tracks.new()
        st = tr.strips.new(act.name, int(1 - (fr - 1)), act)
        if hasattr(st, "action_slot") and act.slots:
            st.action_slot = act.slots[0]
        st.extrapolation = "HOLD"
    return arm

# camera position (needed for facing)
CAM_POS = world(-0.6, -19.5) + Vector((0, 0, 1.7))

# commanders: victory pose, both arms thrown up toward the sky
def hero_pose(arm_obj, bones):
    """bones: name -> (target direction of the bone chain in unit space, roll)
    or a quaternion/euler tuple. Values go into the active action on top of
    the NLA idle pose, so hidden-piece visibility from the baked action stays."""
    from mathutils import Quaternion
    for bname, spec in bones.items():
        pb = arm_obj.pose.bones.get(bname)
        if pb is None:
            print("no bone", bname); continue
        if spec[0] == "aim":
            # point rest direction spec[1] at armature-space direction spec[2],
            # taking the already posed parents into account
            bpy.context.view_layer.update()
            P = pb.parent.matrix.to_quaternion() if pb.parent else Quaternion()
            cur = P @ Vector(spec[1]).normalized()
            W = cur.rotation_difference(Vector(spec[2]).normalized())
            q = P.inverted() @ W @ P
        elif spec[0] == "dir":
            down = Vector(spec[1]).normalized(); tgt = Vector(spec[2]).normalized()
            q = down.rotation_difference(tgt)
        else:
            q = Euler(spec[1], "XYZ").to_quaternion()
        pb.rotation_euler = q.to_euler(pb.rotation_mode)
        pb.keyframe_insert("rotation_euler", frame=1)

POSE = os.environ.get("POSE", "victory")
cmd_l = place("armcom", -3.6, 0.0, action="idle", frame=1)
cmd_r = place("corcom", 6.4, 0.2, action="idle", frame=1)
for o, d in ((cmd_l, -0.30), (cmd_r, 0.34)):
    o.rotation_euler.z += d
if POSE == "victory":
    # unit space: -Y = front, -X = unit's right, +Z = up. Arms are swung up
    # sideways (mostly about the Y axis) so they frame the head, not hide it.
    hero_pose(cmd_l, {
        "ruparm": ("dir", (-0.25, 0.0, -1.0), (-0.52, -0.12, 0.85)),
        "rloarm": ("eul", (-0.15, 0.12, 0.0)),
        "luparm": ("dir", (0.29, 0.0, -1.0), (0.42, -0.18, 0.89)),
        "head": ("eul", (-0.12, 0.0, 0.0)),
        "torso": ("eul", (-0.05, 0.0, 0.0)),
    })
    hero_pose(cmd_r, {
        "luparm": ("dir", (0.22, 0.15, -0.95), (0.55, 0.12, 0.83)),
        "ruparm": ("dir", (-0.17, 0.17, -0.95), (-0.40, 0.05, 0.92)),
        "biggun": ("aim", (0.0, -1.68, -0.47), (-0.42, -0.30, 0.86)),
        "nanolathe": ("aim", (-0.03, -1.77, -1.09), (0.55, -0.30, 0.78)),
        "head": ("eul", (-0.12, 0.0, 0.0)),
        "torso": ("eul", (-0.05, 0.0, 0.0)),
    })

# a pair of light bots in front, between the commanders
for rx, fy, u in ((2.0, -0.6, "corak"), (3.9, 0.3, "corthud")):
    o = place(u, rx, fy, action="move")
    o.rotation_euler.z += 0.25

# T3 background
place("armbanth", -17, 30, action="move", frame=18)
place("corkorg", 4, 52, action="move", frame=30)
place("corjugg", -27, 58, action="move", frame=10)

# organic army behind the commanders, advancing toward the camera
def squad(units, cx, cy, spread, n, action="move"):
    for i in range(n):
        u = random.choice(units)
        rx = cx + random.uniform(-spread, spread)
        fy = cy + random.uniform(-spread * 0.8, spread * 0.8)
        jitter = random.uniform(-0.35, 0.35)
        o = place(u, rx, fy, action=action)
        o.rotation_euler.z += jitter

squad(["armpw", "armpw", "armrock", "armham", "armwar"], -7.5, 12, 4.5, 9)
squad(["armfido", "armzeus", "armsnipe"], -11, 21, 4.5, 5)
squad(["armbull", "armstump", "armmart"], -4, 25, 5, 4)
squad(["corak", "corak", "corstorm", "corthud"], 8, 13, 4.5, 8)
squad(["corcan", "corsumo", "cormort"], 12, 22, 5, 4)
squad(["corgol", "correap", "corlevlr"], 6, 28, 5, 4)

# air: gunships close, fighters/bombers higher and further
def air(u, rx, fy, alt, bank=0.0, pitch=0.0, act="activate_loop"):
    o = place(u, rx, fy, action=act if act in load_unit(u)[2] else "activate", frame=-1, lift=alt, tilt=(pitch, bank))
    return o

air("armbrawl", -6, 18, 7.5, 0.12, 0.08)
air("armbrawl", -9.5, 22, 8.5, 0.05, 0.08)
air("corape", 9, 17, 7.0, -0.1, 0.1)
air("corape", 12.5, 21, 8.2, -0.05, 0.1)
air("corape", 5.5, 24, 9.0, 0.0, 0.1)
air("armhawk", -16, 40, 17, 0.45, 0.05)
air("armhawk", -13, 44, 18.5, 0.45, 0.05)
air("corvamp", 18, 46, 19, -0.5, 0.05)
air("armthund", -4, 52, 15, 0.08, 0.0)
air("armthund", -1, 55, 15.5, 0.08, 0.0)
air("armthund", -7, 55, 15.5, 0.08, 0.0)
air("corhurc", 9, 60, 16.5, -0.1, 0.0)
air("armpnix", 22, 75, 24, -0.3, 0.0)

# Osprey heavy transport carrying a Fatboy (engine: cargo origin = link piece
# moved down by the cargo height, so the Fatboy hangs right under the hull)
TR_POS = [float(v) for v in os.environ.get("TRANSPORT", "2,30,17").split(",")]
trans = place("armhvytrans", TR_POS[0], TR_POS[1], action="activate", frame=-1, lift=TR_POS[2], tilt=(0.07, 0.10))
trans.rotation_euler.z += 0.75
fb = place("armfboy", TR_POS[0], TR_POS[1], action="idle", frame=1)
fb_mesh = bpy.data.objects[fb.name + "_mesh"]
fb_h = max(v.co.z for v in fb_mesh.data.vertices)
fb.parent = trans
fb.parent_type = "BONE"
fb.parent_bone = "link"
fb.matrix_parent_inverse.identity()
link_len = trans.data.bones["link"].length
fb.location = (0.0, -link_len, -fb_h + 0.15)
fb.rotation_euler = (0.0, 0.0, 0.0)
# dangling legs
hero_pose(fb, {"lthigh": ("eul", (0.25, 0.0, 0.05)), "rthigh": ("eul", (0.15, 0.0, -0.05)),
               "lleg": ("eul", (-0.2, 0.0, 0.0)), "rleg": ("eul", (-0.1, 0.0, 0.0))})

for o in list(sc.objects):
    if o.type == "EMPTY" and o.instance_type == "COLLECTION":
        d = o.location - A
        rx, fy = d.dot(R), d.dot(F)
        if -16 < fy < 16 and abs(rx) < 18 + max(0, fy):
            bpy.data.objects.remove(o)

# ---------------------------------------------------------------- ocean beyond the map
if "water" in bpy.data.objects:
    w = bpy.data.objects["water"]
    w.scale = (40, 40, 1)

# ---------------------------------------------------------------- sky
SUN_AZ_OFF = math.radians(float(os.environ.get('SUN_OFF', '-2')))  # + = right of frame centre
SUN_EL = math.radians(float(os.environ.get('SUN_EL', '4.5')))
sun_dir_xy = Vector((math.sin(HEAD + SUN_AZ_OFF), math.cos(HEAD + SUN_AZ_OFF), 0))
sun_dir = Vector((sun_dir_xy.x * math.cos(SUN_EL), sun_dir_xy.y * math.cos(SUN_EL), math.sin(SUN_EL)))

world_ = bpy.data.worlds.new("Sunset Sky")
sc.world = world_
world_.use_nodes = True
N = world_.node_tree.nodes; L = world_.node_tree.links
N.clear()
out = N.new("ShaderNodeOutputWorld"); out.location = (1400, 0)
bg = N.new("ShaderNodeBackground"); bg.location = (1200, 0)
sky = N.new("ShaderNodeTexSky"); sky.location = (0, 300)
types = [e.identifier for e in sky.bl_rna.properties["sky_type"].enum_items]
sky.sky_type = "MULTIPLE_SCATTERING" if "MULTIPLE_SCATTERING" in types else "NISHITA"
sky.sun_disc = True
sky.sun_size = math.radians(1.6)
sky.sun_intensity = 1.0
sky.sun_elevation = SUN_EL
# Blender sky: rotation 0 = sun toward +Y? use atan2 for +X based azimuth
sky.sun_rotation = math.atan2(sun_dir.x, sun_dir.y)
sky.altitude = 200.0
sky.air_density = 1.3
sky.aerosol_density = 0.6
sky.ozone_density = 2.5

# clouds: project view direction onto a cloud plane
tc = N.new("ShaderNodeTexCoord"); tc.location = (-1400, -200)
sep = N.new("ShaderNodeSeparateXYZ"); sep.location = (-1200, -200)
L.new(tc.outputs["Generated"], sep.inputs[0])
zc = N.new("ShaderNodeMath"); zc.operation = "MAXIMUM"; zc.inputs[1].default_value = 0.035; zc.location = (-1000, -350)
L.new(sep.outputs[2], zc.inputs[0])
def m(op, a, b, loc):
    n = N.new("ShaderNodeMath"); n.operation = op; n.location = loc
    for i, v in enumerate((a, b)):
        if isinstance(v, (int, float)): n.inputs[i].default_value = v
        else: L.new(v, n.inputs[i])
    return n.outputs[0]
u = m("DIVIDE", sep.outputs[0], zc.outputs[0], (-800, -100))
v = m("DIVIDE", sep.outputs[1], zc.outputs[0], (-800, -250))
comb = N.new("ShaderNodeCombineXYZ"); comb.location = (-600, -150)
L.new(u, comb.inputs[0]); L.new(v, comb.inputs[1]); comb.inputs[2].default_value = 3.7
mapn = N.new("ShaderNodeMapping"); mapn.location = (-450, -150)
mapn.inputs["Scale"].default_value = (0.55, 1.1, 1.0)
L.new(comb.outputs[0], mapn.inputs[0])
noise = N.new("ShaderNodeTexNoise"); noise.location = (-250, -150)
noise.inputs["Scale"].default_value = 1.6
noise.inputs["Detail"].default_value = 12.0
noise.inputs["Roughness"].default_value = 0.62
if "Lacunarity" in noise.inputs: noise.inputs["Lacunarity"].default_value = 2.1
L.new(mapn.outputs[0], noise.inputs["Vector"])
cov = N.new("ShaderNodeMapRange"); cov.location = (-50, -150)
cov.inputs["From Min"].default_value = 0.48
cov.inputs["From Max"].default_value = 0.63
L.new(noise.outputs["Fac"], cov.inputs[0])
# fade toward horizon and keep the sun disc itself clear
hz = N.new("ShaderNodeMapRange"); hz.location = (-50, -400)
hz.inputs["From Min"].default_value = 0.004
hz.inputs["From Max"].default_value = 0.07
L.new(sep.outputs[2], hz.inputs[0])
dotn = N.new("ShaderNodeVectorMath"); dotn.operation = "DOT_PRODUCT"; dotn.location = (-1000, -600)
L.new(tc.outputs["Generated"], dotn.inputs[0]); dotn.inputs[1].default_value = tuple(sun_dir)
sunclear = N.new("ShaderNodeMapRange"); sunclear.location = (-50, -650)
sunclear.inputs["From Min"].default_value = 0.9993
sunclear.inputs["From Max"].default_value = 0.9975
L.new(dotn.outputs["Value"], sunclear.inputs[0])
mask = m("MULTIPLY", cov.outputs[0], hz.outputs[0], (150, -300))
mask = m("MULTIPLY", mask, sunclear.outputs[0], (300, -300))
mask = m("MULTIPLY", mask, 0.92, (450, -300))
# cloud colour: derived from the sky luminance, warm/bright toward the sun
sunw = N.new("ShaderNodeMapRange"); sunw.location = (150, -600)
sunw.inputs["From Min"].default_value = 0.6
sunw.inputs["From Max"].default_value = 1.0
L.new(dotn.outputs["Value"], sunw.inputs[0])
sunw2 = m("POWER", sunw.outputs[0], 4.0, (300, -600))
bw = N.new("ShaderNodeRGBToBW"); bw.location = (300, 0)
L.new(sky.outputs["Color"], bw.inputs[0])
# clamp the luminance so the sun disc itself does not leak into the clouds
lum = m("MINIMUM", bw.outputs[0], 0.5, (450, 0))
# thicker cloud = darker core
dens = N.new("ShaderNodeMapRange"); dens.location = (300, -800)
dens.inputs["From Min"].default_value = 0.62
dens.inputs["From Max"].default_value = 0.9
dens.inputs["To Min"].default_value = 1.55
dens.inputs["To Max"].default_value = 0.85
L.new(noise.outputs["Fac"], dens.inputs[0])
base = m("MULTIPLY", lum, dens.outputs[0], (600, -100))
ccol = N.new("ShaderNodeMix"); ccol.data_type = "RGBA"; ccol.location = (600, -500)
L.new(sunw2, ccol.inputs[0])
ccol.inputs[6].default_value = (0.92, 0.93, 1.0, 1)
ccol.inputs[7].default_value = (4.5, 2.6, 1.3, 1)
skyscale = N.new("ShaderNodeMix"); skyscale.data_type = "RGBA"; skyscale.blend_type = "MULTIPLY"; skyscale.location = (850, -350)
skyscale.inputs[0].default_value = 1.0
L.new(ccol.outputs[2], skyscale.inputs[6]); L.new(base, skyscale.inputs[7])
final = N.new("ShaderNodeMix"); final.data_type = "RGBA"; final.location = (1000, 100)
L.new(mask, final.inputs[0])
hsv = N.new("ShaderNodeHueSaturation"); hsv.location = (700, 300)
hsv.inputs["Saturation"].default_value = 1.35
L.new(sky.outputs["Color"], hsv.inputs["Color"])
L.new(hsv.outputs[0], final.inputs[6])
L.new(skyscale.outputs[2], final.inputs[7])
L.new(final.outputs[2], bg.inputs["Color"])
bg.inputs["Strength"].default_value = 1.0
L.new(bg.outputs[0], out.inputs["Surface"])
world_.mist_settings.start = 25.0
world_.mist_settings.depth = 450.0
world_.mist_settings.falloff = "QUADRATIC"

# ---------------------------------------------------------------- emission
EMIS = float(os.environ.get("EMIS", "8"))
for g in bpy.data.node_groups:
    if g.name.startswith("BAR Emission"):
        for n in g.nodes:
            if n.type == "VALUE":
                n.outputs[0].default_value = EMIS

# ---------------------------------------------------------------- atmosphere
VOL = float(os.environ.get("VOL", "0.0018"))
if VOL > 0:
    bpy.ops.mesh.primitive_cube_add(size=1.0)
    box = bpy.context.active_object; box.name = "Atmosphere"
    box.location = A + F * 120 + Vector((0, 0, 30))
    box.scale = (700, 700, 90)
    box.rotation_euler.z = -HEAD
    vm = bpy.data.materials.new("Atmosphere")
    vm.use_nodes = True
    vn = vm.node_tree.nodes; vn.clear()
    vo = vn.new("ShaderNodeOutputMaterial")
    vs = vn.new("ShaderNodeVolumeScatter")
    vs.inputs["Density"].default_value = VOL
    vs.inputs["Anisotropy"].default_value = float(os.environ.get("ANISO", "0.3"))
    vs.inputs["Color"].default_value = (0.92, 0.95, 1.0, 1)
    vm.node_tree.links.new(vs.outputs[0], vo.inputs["Volume"])
    box.data.materials.append(vm)
    box.visible_shadow = True

# ---------------------------------------------------------------- camera
camd = bpy.data.cameras.new("Hero Camera")
camd.lens = 35
camd.sensor_width = 36
camd.clip_start = 0.1
camd.clip_end = 5000
cam = bpy.data.objects.new("Hero Camera", camd)
sc.collection.objects.link(cam)
cam.location = CAM_POS
focus = (world(-3.6, 0) + world(6.4, 0.2)) * 0.5 + Vector((0, 0, 3.0))
look = focus + F * 10.0 + Vector((0, 0, 1.9))
d = look - cam.location
cam.rotation_euler = d.to_track_quat("-Z", "Y").to_euler()
camd.dof.use_dof = True
camd.dof.focus_distance = (focus - cam.location).length
camd.dof.aperture_fstop = 4.0
camd.dof.aperture_blades = 7
sc.camera = cam
# soft fill from behind the camera so the backlit commanders stay readable
ld = bpy.data.lights.new("Fill", "SUN"); ld.angle = math.radians(25)
ld.energy = FILL; ld.color = (0.72, 0.82, 1.0); ld.use_shadow = True; ld.angle = math.radians(50)
fill = bpy.data.objects.new("Fill", ld); sc.collection.objects.link(fill)
fdir = (-F * 1.0 - R * 0.5).normalized(); fdir.z = 0.45
fill.rotation_euler = (-fdir).to_track_quat("-Z", "Y").to_euler()

# ---------------------------------------------------------------- render settings
sc.render.engine = "CYCLES"
sc.cycles.device = "CPU"
sc.cycles.samples = 256
sc.cycles.use_adaptive_sampling = True
sc.cycles.adaptive_threshold = 0.02
sc.cycles.use_denoising = True
try:
    sc.cycles.denoiser = "OPENIMAGEDENOISE"
except Exception:
    pass
sc.cycles.max_bounces = 6
sc.cycles.diffuse_bounces = 3
sc.cycles.glossy_bounces = 3
sc.cycles.transmission_bounces = 4
sc.cycles.transparent_max_bounces = 12
sc.cycles.caustics_reflective = False
sc.cycles.volume_bounces = 1
try:
    world_.cycles.sampling_method = "MANUAL"; world_.cycles.sample_map_resolution = 2048
except Exception as e:
    print("world sampling", e)
sc.cycles.caustics_refractive = False
sc.cycles.blur_glossy = 1.0
sc.render.resolution_x = 1920
sc.render.resolution_y = 1080
sc.render.resolution_percentage = 100
sc.frame_start = sc.frame_end = 1
sc.frame_set(1)
sc.view_settings.view_transform = "AgX"
for look_name in ("AgX - Punchy", "Punchy", "AgX - Medium High Contrast"):
    try:
        sc.view_settings.look = look_name
        break
    except TypeError:
        pass
sc.view_settings.exposure = float(os.environ.get("EXPO", "-0.4"))
vl = sc.view_layers[0]
vl.use_pass_mist = True

# compositor: aerial perspective, bloom, streak flares, lens ghosts, sun
# beams, chromatic aberration and a soft vignette
from bpy_extras.object_utils import world_to_camera_view
def glare(src, typ, loc, **kw):
    g = CN.new("CompositorNodeGlare"); g.location = loc
    g.inputs["Type"].default_value = typ
    try:
        g.inputs["Quality"].default_value = "High"
    except Exception:
        pass
    for k, v in kw.items():
        k = k.replace("_", " ")
        if k in g.inputs:
            g.inputs[k].default_value = v
        else:
            print("glare: no input", k)
    CL.new(src, g.inputs["Image"])
    return g.outputs["Image"]
try:
    ng = bpy.data.node_groups.new("Hero Comp", "CompositorNodeTree")
    sc.compositing_node_group = ng
    CN = ng.nodes; CL = ng.links
    rl = CN.new("CompositorNodeRLayers"); rl.location = (0, 0)
    fog = CN.new("ShaderNodeMix"); fog.data_type = "RGBA"; fog.location = (300, 0)
    mf = CN.new("ShaderNodeMath"); mf.operation = "MULTIPLY"; mf.inputs[1].default_value = float(os.environ.get("MIST", "0")); mf.location = (150, -200)
    geo = CN.new("ShaderNodeMath"); geo.operation = "LESS_THAN"; geo.inputs[1].default_value = 0.999; geo.location = (0, -350)
    CL.new(rl.outputs["Mist"], geo.inputs[0])
    mg = CN.new("ShaderNodeMath"); mg.operation = "MULTIPLY"; mg.location = (100, -300)
    CL.new(rl.outputs["Mist"], mg.inputs[0]); CL.new(geo.outputs[0], mg.inputs[1])
    CL.new(mg.outputs[0], mf.inputs[0])
    CL.new(mf.outputs[0], fog.inputs[0])
    CL.new(rl.outputs["Image"], fog.inputs[6])
    fog.inputs[7].default_value = (0.78, 0.72, 0.68, 1.0)
    img = fog.outputs[2]
    # keep the sun's absurd radiance from flooding every glare pass
    cl = CN.new("ShaderNodeVectorMath"); cl.operation = "MINIMUM"; cl.location = (420, 0)
    c = float(os.environ.get("CLAMP", "16"))
    cl.inputs[1].default_value = (c, c, c)
    CL.new(img, cl.inputs[0])
    img = cl.outputs[0]
    # soft glow around everything bright (sun, emissive lights)
    img = glare(img, "Bloom", (550, 0), Threshold=1.3, Strength=float(os.environ.get("BL_S","0.3")), Size=0.3, Clamp=True, Maximum=3.0)
    # star streaks on the hottest points (emissive parts, sun)
    img = glare(img, "Streaks", (800, 0), Threshold=2.5, Strength=float(os.environ.get("ST_S","0.18")), Streaks=6, Streaks_Angle=math.radians(12),
                Fade=0.86, Iterations=4, Color_Modulation=0.35, Clamp=True, Maximum=12.0)
    # lens ghosts from the sun
    img = glare(img, "Ghosts", (1050, 0), Threshold=float(os.environ.get("GH_T","20")), Strength=float(os.environ.get("GH_S","0.012")), Iterations=4, Color_Modulation=0.6)
    # crepuscular rays
    sp = world_to_camera_view(sc, cam, cam.location + sun_dir * 1000.0)
    img = glare(img, "Sun Beams", (1300, 0), Threshold=4.0, Strength=float(os.environ.get("SB_S","0.05")), Size=0.2, Sun_Position=(sp.x, sp.y))
    # chromatic aberration growing toward the frame edges
    ld_ = CN.new("CompositorNodeLensdist"); ld_.location = (1550, 0)
    ld_.inputs["Distortion"].default_value = float(os.environ.get("DISTORT", "-0.012"))
    ld_.inputs["Dispersion"].default_value = float(os.environ.get("DISPERSION", "0.014"))
    ld_.inputs["Fit"].default_value = True
    CL.new(img, ld_.inputs["Image"])
    img = ld_.outputs[0]
    # vignette: blurred ellipse mask multiplied in
    em = CN.new("CompositorNodeEllipseMask"); em.location = (1550, -300)
    em.inputs["Size"].default_value = (0.92, 0.80)
    bl = CN.new("CompositorNodeBlur"); bl.location = (1750, -300)
    try:
        bl.inputs["Size"].default_value = (300, 300)
    except Exception as e:
        print("blur size", e, [i.name for i in bl.inputs])
    CL.new(em.outputs[0], bl.inputs["Image"])
    vg = CN.new("ShaderNodeMapRange"); vg.location = (1950, -300)
    vg.inputs["To Min"].default_value = 1.0 - float(os.environ.get("VIGNETTE", "0.35"))
    CL.new(bl.outputs[0], vg.inputs[0])
    mul = CN.new("ShaderNodeMix"); mul.data_type = "RGBA"; mul.blend_type = "MULTIPLY"; mul.location = (2150, 0)
    mul.inputs[0].default_value = 1.0
    CL.new(img, mul.inputs[6]); CL.new(vg.outputs[0], mul.inputs[7])
    go = CN.new("NodeGroupOutput"); go.location = (2400, 0)
    ng.interface.new_socket("Image", in_out="OUTPUT", socket_type="NodeSocketColor")
    CL.new(mul.outputs[2], go.inputs[0])
except Exception as e:
    print("compositor setup failed:", e)

bpy.context.preferences.filepaths.save_version = 0
bpy.ops.wm.save_as_mainfile(filepath=OUT, compress=True)
print("saved", OUT, "units placed:", sum(count.values()))
