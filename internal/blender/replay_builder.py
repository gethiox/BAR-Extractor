# barex replay builder: turns a bake manifest (Go side) into an animated
# Blender scene on top of an exported map.
#   blender -b --python replay_builder.py -- bake.json map.blend|- out.blend
import bpy
import json
import math
import os
import sys
import time

import numpy as np

T0 = time.time()


def log(*a):
    print("[BAR-Extractor] %6.1fs" % (time.time() - T0), *a, flush=True)


class Blob:
    def __init__(self, path):
        self.data = np.memmap(path, dtype=np.uint8, mode="r")

    def get(self, ref, dtype=np.float32):
        if ref is None:
            return None
        n = ref["count"]
        off = ref["off"]
        dt = {"f32": np.float32, "u32": np.uint32, "i32": np.int32}[ref["type"]]
        return np.frombuffer(self.data, dtype=dt, count=n, offset=off)


INTERP = {"CONSTANT": 0, "LINEAR": 1, "BEZIER": 2}


def ensure_fcurve(action, obj, data_path, index, group=None):
    if hasattr(action, "fcurve_ensure_for_datablock"):
        if group:
            return action.fcurve_ensure_for_datablock(obj, data_path, index=index, group_name=group)
        return action.fcurve_ensure_for_datablock(obj, data_path, index=index)
    fc = action.fcurves.find(data_path, index=index)
    if fc is None:
        fc = action.fcurves.new(data_path, index=index, action_group=group or "")
    return fc


def new_action(obj, name):
    ad = obj.animation_data_create()
    act = bpy.data.actions.new(name)
    ad.action = act
    if hasattr(ad, "action_slot") and ad.action_slot is None and hasattr(act, "slots"):
        try:
            ad.action_slot = act.slots.new(id_type="OBJECT", name=obj.name)
        except Exception:
            pass
    return act


def put_keys(fc, frames, values, interp):
    n = len(frames)
    co = np.empty(n * 2, dtype=np.float32)
    co[0::2] = frames
    co[1::2] = values
    fc.keyframe_points.add(n)
    fc.keyframe_points.foreach_set("co", co)
    fc.keyframe_points.foreach_set("interpolation", np.full(n, interp, dtype=np.int32))
    if interp == 2:
        # automatic clamped handles: smooth but no overshoot
        h = np.full(n, 4, dtype=np.int32)  # AUTO_CLAMPED
        fc.keyframe_points.foreach_set("handle_left_type", h)
        fc.keyframe_points.foreach_set("handle_right_type", h)
    fc.update()


def apply_channel(blob, act, obj, target, path, ch, dim, interp, group):
    """target: the RNA struct owning `path`. Sets the constant values, then
    keys the animated components."""
    if ch is None:
        return
    prop = getattr(target, path)
    c = ch["c"]
    for i in range(dim):
        prop[i] = c[i]
    keys = ch.get("k")
    if not keys:
        return
    full = path if target is obj else target.path_from_id(path)
    for k in keys:
        fc = ensure_fcurve(act, obj, full, k["i"], group)
        put_keys(fc, blob.get(k["f"]), blob.get(k["v"]), interp)


def apply_scalar(blob, act, obj, prop, ch, interp, group, scale=1.0):
    """custom property channel (dim 1)"""
    if ch is None:
        return
    obj[prop] = ch["c"][0] * scale
    keys = ch.get("k")
    if not keys:
        return
    fc = ensure_fcurve(act, obj, '["%s"]' % prop, 0, group)
    put_keys(fc, blob.get(keys[0]["f"]), blob.get(keys[0]["v"]) * scale, interp)


def key_visibility(act, obj, start, end, frame_end):
    """Hide the object before start and after end (constant keys)."""
    keys = []
    if start > 1:
        keys += [(1, 1.0), (start, 0.0)]
    else:
        keys += [(start, 0.0)]
    if end is not None and end >= 0 and end < frame_end:
        keys += [(end + 1, 1.0)]
    if len(keys) == 1:
        obj.hide_render = False
        obj.hide_viewport = False
        return
    for path in ("hide_render", "hide_viewport"):
        fc = ensure_fcurve(act, obj, path, 0, "visibility")
        fr = np.array([k[0] for k in keys], dtype=np.float32)
        v = np.array([k[1] for k in keys], dtype=np.float32)
        put_keys(fc, fr, v, 0)


# ------------------------------------------------------------------ prototypes

def load_def(name, blend):
    with bpy.data.libraries.load(blend, link=False) as (src, dst):
        dst.objects = [n for n in src.objects if n in (name, name + "_mesh")]
        dst.actions = [a for a in src.actions if a.startswith(name + "|idle") or a == name + "|idle"]
    arm = next((o for o in dst.objects if o and o.type == "ARMATURE"), None)
    mesh = next((o for o in dst.objects if o and o.type == "MESH"), None)
    if arm is None or mesh is None:
        return None
    # pieces hidden at rest: evaluate the idle action's first frame on the
    # .vis bones (exporter convention: scale 0 = hidden)
    hidden = set()
    idle = next((a for a in dst.actions if a), None)
    tmp_coll = bpy.data.collections.new("_tmp_" + name)
    bpy.context.scene.collection.children.link(tmp_coll)
    tmp_coll.objects.link(arm)
    if idle is not None:
        ad = arm.animation_data_create()
        ad.action = idle
        if hasattr(ad, "action_slot") and len(getattr(idle, "slots", [])) > 0:
            try:
                ad.action_slot = idle.slots[0]
            except Exception:
                pass
        for t in list(ad.nla_tracks):
            ad.nla_tracks.remove(t)
        bpy.context.scene.frame_set(int(idle.frame_range[0]))
        for pb in arm.pose.bones:
            if pb.name.endswith(".vis") and pb.scale[0] < 0.5:
                hidden.add(pb.name)
    tmp_coll.objects.unlink(arm)
    bpy.data.collections.remove(tmp_coll)
    arm.animation_data_clear()
    for pb in arm.pose.bones:
        pb.location = (0, 0, 0)
        pb.rotation_quaternion = (1, 0, 0, 0)
        pb.rotation_euler = (0, 0, 0)
        pb.scale = (0, 0, 0) if pb.name in hidden else (1, 1, 1)
    zs = [v.co.z for v in mesh.data.vertices]
    height = (max(zs) if zs else 1.0)
    return {"arm": arm, "mesh": mesh, "hidden": hidden, "height": height}


def add_build_effect(m):
    """Units under construction: geometry above the build level is cut away
    and a glowing band marks the build edge (object attributes
    barex_build 0..1 and barex_height)."""
    if m.node_tree is None or m.get("barex_build_fx"):
        return
    N = m.node_tree.nodes
    L = m.node_tree.links
    out = next((n for n in N if n.type == "OUTPUT_MATERIAL" and n.is_active_output), None)
    if out is None or not out.inputs["Surface"].is_linked:
        return
    src = out.inputs["Surface"].links[0].from_socket
    x0, y0 = out.location.x, out.location.y - 400
    tc = N.new("ShaderNodeTexCoord")
    tc.location = (x0 - 900, y0)
    sep = N.new("ShaderNodeSeparateXYZ")
    sep.location = (x0 - 700, y0)
    L.new(tc.outputs["Object"], sep.inputs[0])
    ab = N.new("ShaderNodeAttribute")
    ab.attribute_type = "OBJECT"
    ab.attribute_name = "barex_build"
    ab.location = (x0 - 900, y0 - 250)
    ah = N.new("ShaderNodeAttribute")
    ah.attribute_type = "OBJECT"
    ah.attribute_name = "barex_height"
    ah.location = (x0 - 900, y0 - 450)
    cut = _m(N, L, "MULTIPLY", ab.outputs["Fac"], ah.outputs["Fac"], None, (x0 - 650, y0 - 300))
    cut = _m(N, L, "MULTIPLY", cut, 1.02, None, (x0 - 500, y0 - 300))
    below = _m(N, L, "LESS_THAN", sep.outputs["Z"], cut, None, (x0 - 350, y0))
    done = _m(N, L, "GREATER_THAN", ab.outputs["Fac"], 0.999, None, (x0 - 350, y0 - 150))
    mask = _m(N, L, "MAXIMUM", below, done, None, (x0 - 200, y0))
    ac = N.new("ShaderNodeAttribute")
    ac.attribute_type = "OBJECT"
    ac.attribute_name = "barex_cloak"
    ac.location = (x0 - 900, y0 - 650)
    vis = _m(N, L, "MULTIPLY_ADD", ac.outputs["Fac"], -0.8, 1.0, (x0 - 350, y0 + 150))
    mask = _m(N, L, "MULTIPLY", mask, vis, None, (x0 - 150, y0 + 100))
    band_lo = _m(N, L, "MULTIPLY", ah.outputs["Fac"], 0.06, None, (x0 - 500, y0 - 500))
    band_lo = _m(N, L, "SUBTRACT", cut, band_lo, None, (x0 - 350, y0 - 500))
    inband = _m(N, L, "GREATER_THAN", sep.outputs["Z"], band_lo, None, (x0 - 200, y0 - 400))
    notdone = _m(N, L, "SUBTRACT", 1.0, done, None, (x0 - 200, y0 - 550))
    band = _m(N, L, "MULTIPLY", inband, notdone, None, (x0 - 50, y0 - 450))
    band = _m(N, L, "MULTIPLY", band, below, None, (x0 + 50, y0 - 450))
    em = N.new("ShaderNodeEmission")
    em.location = (x0 - 50, y0 - 650)
    em.inputs["Color"].default_value = (0.25, 1.0, 0.55, 1)
    st = _m(N, L, "MULTIPLY", band, 6.0, None, (x0 + 100, y0 - 600))
    L.new(st, em.inputs["Strength"])
    add = N.new("ShaderNodeAddShader")
    add.location = (x0 + 150, y0 - 200)
    L.new(src, add.inputs[0])
    L.new(em.outputs[0], add.inputs[1])
    tr = N.new("ShaderNodeBsdfTransparent")
    tr.location = (x0 + 150, y0 - 350)
    mix = N.new("ShaderNodeMixShader")
    mix.location = (x0 + 300, y0 - 200)
    L.new(mask, mix.inputs[0])
    L.new(tr.outputs[0], mix.inputs[1])
    L.new(add.outputs[0], mix.inputs[2])
    L.new(mix.outputs[0], out.inputs["Surface"])
    m["barex_build_fx"] = 1


def team_materials(protos, teams):
    """Per team copies of every unit material with its own team colour."""
    base_group = bpy.data.node_groups.get("BAR Team Color")
    groups = {}
    for tid, t in teams.items():
        if base_group is None:
            break
        g = base_group.copy()
        g.name = "Team %s %s" % (tid, t.get("name", ""))
        for n in g.nodes:
            if n.type == "RGB":
                c = t["color"]
                n.outputs[0].default_value = (c[0], c[1], c[2], 1.0)
        groups[tid] = g
    cache = {}

    def get(mat, tid):
        key = (mat.name, tid)
        if key in cache:
            return cache[key]
        g = groups.get(tid)
        if g is None or mat.node_tree is None:
            cache[key] = mat
            return mat
        m = mat.copy()
        m.name = "%s team%s" % (mat.name, tid)
        for n in m.node_tree.nodes:
            if n.type == "GROUP" and n.node_tree and n.node_tree.name.startswith("BAR Team Color"):
                n.node_tree = g
        add_build_effect(m)
        cache[key] = m
        return m
    return get


# ------------------------------------------------------------------ effects

def fx_material(name, color, strength, kind):
    m = bpy.data.materials.new(name)
    m.use_nodes = True
    N = m.node_tree.nodes
    L = m.node_tree.links
    N.clear()
    out = N.new("ShaderNodeOutputMaterial")
    out.location = (600, 0)
    attr = N.new("ShaderNodeAttribute")
    attr.attribute_type = "OBJECT"
    attr.attribute_name = "fx_power"
    attr.location = (-600, -200)
    em = N.new("ShaderNodeEmission")
    em.location = (200, 0)
    if kind in ("explosion", "smoke"):
        # turbulent fireball / smoke puff driven by fx_power (1 -> 0)
        tc = N.new("ShaderNodeTexCoord")
        tc.location = (-1200, 200)
        noise = N.new("ShaderNodeTexNoise")
        noise.location = (-1000, 200)
        noise.inputs["Scale"].default_value = 3.5
        noise.inputs["Detail"].default_value = 10.0
        noise.inputs["Roughness"].default_value = 0.7
        if "Distortion" in noise.inputs:
            noise.inputs["Distortion"].default_value = 0.6
        L.new(tc.outputs["Object"], noise.inputs["Vector"])
        # heat = power * (0.55 + 0.9 noise)
        # contrast the noise around 0.5 so the fireball has hot cores and dark folds
        nc = N.new("ShaderNodeMapRange")
        nc.location = (-850, 350)
        nc.inputs["From Min"].default_value = 0.3
        nc.inputs["From Max"].default_value = 0.7
        L.new(noise.outputs["Fac"], nc.inputs["Value"])
        nm = _m(N, L, "MULTIPLY_ADD", nc.outputs[0], 1.1, 0.25, (-800, 200))
        heat = _m(N, L, "MULTIPLY", nm, attr.outputs["Fac"], None, (-600, 100))
        heat = _m(N, L, "MINIMUM", heat, 0.92, None, (-500, 100))
        mask = N.new("ShaderNodeMapRange")
        mask.location = (-600, -150)
        # erode with falling power: low noise areas vanish first
        L.new(noise.outputs["Fac"], mask.inputs["Value"])
        thr = _m(N, L, "SUBTRACT", 1.0, attr.outputs["Fac"], None, (-800, -300))
        thr = _m(N, L, "MULTIPLY", thr, 0.6, None, (-700, -300))
        thr2 = _m(N, L, "ADD", thr, 0.12, None, (-650, -400))
        L.new(thr, mask.inputs["From Min"])
        L.new(thr2, mask.inputs["From Max"])
        # soft silhouette: fade towards grazing angles, broken up by noise
        lw = N.new("ShaderNodeLayerWeight")
        lw.location = (-850, -600)
        lw.inputs["Blend"].default_value = 0.5
        edge = N.new("ShaderNodeMapRange")
        edge.location = (-600, -600)
        edge.inputs["From Min"].default_value = 0.55
        edge.inputs["From Max"].default_value = 0.95
        edge.inputs["To Min"].default_value = 1.0
        edge.inputs["To Max"].default_value = 0.0
        ef = _m(N, L, "MULTIPLY_ADD", noise.outputs["Fac"], 0.5, 0.0, (-800, -750))
        efv = _m(N, L, "ADD", lw.outputs["Facing"], ef, None, (-700, -700))
        efv = _m(N, L, "SUBTRACT", efv, 0.25, None, (-650, -700))
        L.new(efv, edge.inputs["Value"])
        tr = N.new("ShaderNodeBsdfTransparent")
        tr.location = (200, -250)
        mix = N.new("ShaderNodeMixShader")
        mix.location = (420, 0)
        if kind == "explosion":
            ramp = N.new("ShaderNodeValToRGB")
            ramp.location = (-350, 250)
            cr = ramp.color_ramp
            cr.elements[0].position = 0.0
            cr.elements[0].color = (0.02, 0.015, 0.012, 1)
            cr.elements[1].position = 1.0
            cr.elements[1].color = (1.0, 0.85, 0.55, 1)
            for pos, col in ((0.3, (0.3, 0.03, 0.0, 1)), (0.6, (1.0, 0.28, 0.02, 1)), (0.85, (1.0, 0.6, 0.15, 1))):
                e = cr.elements.new(pos)
                e.color = col
            L.new(heat, ramp.inputs[0])
            L.new(ramp.outputs[0], em.inputs["Color"])
            st = _m(N, L, "POWER", heat, 3.0, None, (-350, 0))
            st = _m(N, L, "MULTIPLY", st, strength, None, (-200, 0))
            L.new(st, em.inputs["Strength"])
            # cooled parts read as dark smoke
            smk = N.new("ShaderNodeBsdfPrincipled")
            smk.location = (0, 350)
            smk.inputs["Base Color"].default_value = (0.06, 0.055, 0.05, 1)
            smk.inputs["Roughness"].default_value = 1.0
            hm = N.new("ShaderNodeMapRange")
            hm.location = (-200, 450)
            hm.inputs["From Min"].default_value = 0.15
            hm.inputs["From Max"].default_value = 0.45
            L.new(heat, hm.inputs["Value"])
            mix2 = N.new("ShaderNodeMixShader")
            mix2.location = (250, 150)
            L.new(hm.outputs[0], mix2.inputs[0])
            L.new(smk.outputs[0], mix2.inputs[1])
            L.new(em.outputs[0], mix2.inputs[2])
            body = mix2.outputs[0]
        else:
            smk = N.new("ShaderNodeBsdfPrincipled")
            smk.location = (0, 300)
            smk.inputs["Base Color"].default_value = (color[0], color[1], color[2], 1)
            smk.inputs["Roughness"].default_value = 1.0
            body = smk.outputs[0]
            # thin smoke: also scale opacity with power
            mask2 = _m(N, L, "MULTIPLY", mask.outputs[0], attr.outputs["Fac"], None, (-300, -400))
            mask2 = _m(N, L, "MULTIPLY", mask2, edge.outputs[0], None, (-250, -450))
            mask2 = _m(N, L, "MULTIPLY", mask2, 0.35, None, (-200, -400))
            L.new(mask2, mix.inputs[0])
        if kind == "explosion":
            fin = _m(N, L, "MULTIPLY", mask.outputs[0], edge.outputs[0], None, (0, -500))
            # cooled-down parts thin out instead of turning into black blobs
            op = _m(N, L, "MULTIPLY", attr.outputs["Fac"], 3.0, None, (-100, -650))
            op = _m(N, L, "MINIMUM", op, 1.0, None, (0, -650))
            fin = _m(N, L, "MULTIPLY", fin, op, None, (100, -550))
            L.new(fin, mix.inputs[0])
        L.new(tr.outputs[0], mix.inputs[1])
        L.new(body, mix.inputs[2])
        L.new(mix.outputs[0], out.inputs["Surface"])
        set_blend(m)
        return m
    em.inputs["Color"].default_value = (color[0], color[1], color[2], 1)
    em.inputs["Strength"].default_value = strength
    if kind in ("flash", "flame"):
        if kind == "flash":
            st = _m(N, L, "MULTIPLY", attr.outputs["Fac"], strength, None, (0, -200))
        else:
            st = _m(N, L, "MULTIPLY", 1.0, strength, None, (0, -200))
        L.new(st, em.inputs["Strength"])
        tr = N.new("ShaderNodeBsdfTransparent")
        tr.location = (200, -250)
        # soft edge: facing ratio
        lw = N.new("ShaderNodeLayerWeight")
        lw.location = (-200, -400)
        lw.inputs["Blend"].default_value = 0.6
        mix = N.new("ShaderNodeMixShader")
        mix.location = (420, 0)
        L.new(lw.outputs["Facing"], mix.inputs[0])
        L.new(em.outputs[0], mix.inputs[1])
        L.new(tr.outputs[0], mix.inputs[2])
        L.new(mix.outputs[0], out.inputs["Surface"])
        set_blend(m)
        return m
    if kind in ("piece", "missile", "torpedo", "bomb"):
        # dark body with a hot glow scaled by an object attribute
        dif = N.new("ShaderNodeBsdfPrincipled")
        dif.location = (200, 300)
        dif.inputs["Base Color"].default_value = (0.04, 0.035, 0.03, 1)
        if kind == "piece":
            em.inputs["Color"].default_value = (1.0, 0.35, 0.05, 1)
        add = N.new("ShaderNodeAddShader")
        add.location = (400, 100)
        em.inputs["Strength"].default_value = strength * 0.4
        L.new(dif.outputs[0], add.inputs[0])
        L.new(em.outputs[0], add.inputs[1])
        L.new(add.outputs[0], out.inputs["Surface"])
        return m
    L.new(em.outputs[0], out.inputs["Surface"])
    return m


def _m(N, L, op, a, b, c, loc):
    n = N.new("ShaderNodeMath")
    n.operation = op
    n.location = loc
    for i, v in enumerate((a, b, c)):
        if v is None:
            continue
        if isinstance(v, (int, float)):
            n.inputs[i].default_value = v
        else:
            L.new(v, n.inputs[i])
    return n.outputs[0]


def set_blend(m):
    for attr, val in (("surface_render_method", "BLENDED"), ("blend_method", "BLEND")):
        if hasattr(m, attr):
            try:
                setattr(m, attr, val)
            except Exception:
                pass


def fx_mesh(kind, size, length, thick):
    import bmesh
    bm = bmesh.new()
    if kind in ("beam", "lightning"):
        # unit length along Y (scaled per key), centered
        bmesh.ops.create_cone(bm, cap_ends=True, segments=8, radius1=max(thick, 0.01) * 0.5,
                              radius2=max(thick, 0.01) * 0.5, depth=1.0)
        bmesh.ops.rotate(bm, verts=bm.verts, cent=(0, 0, 0), matrix=__import__("mathutils").Matrix.Rotation(math.pi / 2, 3, "X"))
    elif kind == "bolt":
        r = max(thick, 0.01) * 0.5
        bmesh.ops.create_uvsphere(bm, u_segments=10, v_segments=6, radius=r)
        for v in bm.verts:
            v.co.y *= max(length, r * 2) / (2 * r)
            v.co.y -= max(length, r * 2) * 0.4  # tail behind the head
    elif kind == "missile":
        bmesh.ops.create_cone(bm, cap_ends=True, segments=8, radius1=size * 0.5, radius2=0.0, depth=size * 4)
        bmesh.ops.rotate(bm, verts=bm.verts, cent=(0, 0, 0), matrix=__import__("mathutils").Matrix.Rotation(-math.pi / 2, 3, "X"))
    elif kind == "piece":
        bmesh.ops.create_cube(bm, size=size)
    elif kind in ("explosion", "smoke"):
        bmesh.ops.create_icosphere(bm, subdivisions=3, radius=1.0)
    elif kind == "flash":
        bmesh.ops.create_icosphere(bm, subdivisions=2, radius=1.0)
    else:
        bmesh.ops.create_uvsphere(bm, u_segments=10, v_segments=6, radius=max(size, 0.01))
        if kind in ("shell", "dgun", "flame", "bomb"):
            for v in bm.verts:
                if v.co.y < 0:
                    v.co.y *= 3.0  # short glowing trail
    me = bpy.data.meshes.new("fx_" + kind)
    bm.to_mesh(me)
    bm.free()
    for p in me.polygons:
        p.use_smooth = True
    return me


FX_STRENGTH = {"shell": 25, "bolt": 40, "beam": 30, "lightning": 40, "missile": 30, "flame": 5,
               "dgun": 30, "bomb": 10, "torpedo": 5, "piece": 4, "explosion": 5, "smoke": 0, "flash": 12}


def build_fx(man, blob, interp, frame_end, root):
    pools = man.get("fx") or []
    if not pools:
        return
    coll = bpy.data.collections.new("Effects")
    root.children.link(coll)
    n = 0
    for pi, p in enumerate(pools):
        kind = p["kind"]
        if kind == "light":
            for oi, o in enumerate(p["objects"]):
                ld = bpy.data.lights.new("explosion_light", "POINT")
                ld.color = p["color"]
                ld.shadow_soft_size = 0.5
                ob = bpy.data.objects.new("explosion_light", ld)
                coll.objects.link(ob)
                act = new_action(ob, ob.name)
                apply_channel(blob, act, ob, ob, "location", o.get("l"), 3, interp, "fx")
                ob["fx_power"] = 0.0
                ch = o.get("p")
                if ch is not None:
                    # energy in W ~ radius^2: power carries radius already
                    dact = ld.animation_data_create()
                    lact = bpy.data.actions.new(ob.name + "_energy")
                    dact.action = lact
                    if hasattr(dact, "action_slot") and hasattr(lact, "slots"):
                        try:
                            dact.action_slot = lact.slots.new(id_type="LIGHT", name=ld.name)
                        except Exception:
                            pass
                    k = 400.0 * man["scale"] ** 2 * 100
                    ld.energy = ch["c"][0] * k
                    if ch.get("k"):
                        fc = ensure_fcurve(lact, ld, "energy", 0, "fx")
                        put_keys(fc, blob.get(ch["k"][0]["f"]), blob.get(ch["k"][0]["v"]) * k, 1)
                n += 1
            continue
        me = fx_mesh(kind, p.get("size", 0.2), p.get("length", 0.5), p.get("thick", 0.1))
        mat = fx_material("FX %s %s" % (kind, p.get("weapon", "")), p.get("color", (1, 0.6, 0.2)), FX_STRENGTH.get(kind, 20), kind)
        me.materials.append(mat)
        for oi, o in enumerate(p["objects"]):
            ob = bpy.data.objects.new("fx_%s_%s" % (kind, p.get("weapon", "")), me)
            coll.objects.link(ob)
            ob.rotation_mode = "QUATERNION"
            ob.visible_shadow = kind in ("piece", "missile", "torpedo", "bomb", "smoke")
            ob["fx_power"] = 1.0
            act = new_action(ob, ob.name)
            apply_channel(blob, act, ob, ob, "location", o.get("l"), 3, interp, "fx")
            apply_channel(blob, act, ob, ob, "rotation_quaternion", o.get("r"), 4, interp, "fx")
            apply_channel(blob, act, ob, ob, "scale", o.get("s"), 3, interp, "fx")
            apply_scalar(blob, act, ob, "fx_power", o.get("p"), 1, "fx")
            n += 1
    log("built %d effect objects in %d pools" % (n, len(pools)))


# ------------------------------------------------------------------ features

def load_wrecks(unit, blend, store):
    want = [unit + "_dead", unit + "_heap"]
    with bpy.data.libraries.load(blend, link=False) as (src, dst):
        dst.objects = [n for n in src.objects if n in want]
    for o in dst.objects:
        if o is not None:
            store[o.name] = o


def build_features(man, blob, interp, frame_end, root):
    feats = man.get("features") or []
    if not feats:
        return {}
    # the map's statically placed features are replaced by the recorded ones
    old = bpy.data.collections.get("features")
    removed = 0
    reg = man.get("region")
    if old is not None:
        for o in list(old.objects):
            if o.type == "EMPTY" and o.instance_type == "COLLECTION":
                p = o.location
                if reg and not (reg[0] <= p.x <= reg[2] and reg[1] <= p.y <= reg[3]):
                    continue
                bpy.data.objects.remove(o)
                removed += 1
    wrecks = {}
    for unit, blend in (man.get("wreck_blends") or {}).items():
        try:
            load_wrecks(unit, blend, wrecks)
        except Exception as e:
            log("wreck load", unit, e)
    coll = bpy.data.collections.new("Features")
    root.children.link(coll)
    made = missing = 0
    miss = set()
    by_id = {}
    for f in feats:
        name = f["n"]
        lib = bpy.data.collections.get("feat_" + name)
        if lib is not None:
            ob = bpy.data.objects.new(name, None)
            ob.instance_type = "COLLECTION"
            ob.instance_collection = lib
            ob.empty_display_size = 0.5
        elif name in wrecks:
            ob = wrecks[name].copy()
        else:
            missing += 1
            miss.add(name)
            continue
        coll.objects.link(ob)
        by_id[f.get("id", -1)] = ob
        ob.rotation_mode = "QUATERNION"
        ob["bar_feature"] = name
        act = None
        if f["l"].get("k") or f["r"].get("k") or f["s"] > 1 or f["e"] >= 0:
            act = new_action(ob, ob.name)
        apply_channel(blob, act, ob, ob, "location", f["l"], 3, interp, "feature")
        apply_channel(blob, act, ob, ob, "rotation_quaternion", f["r"], 4, interp, "feature")
        if act is not None:
            key_visibility(act, ob, f["s"], f["e"] if f["e"] >= 0 else None, frame_end)
        made += 1
    log("features: %d placed (map had %d), %d without model%s" % (made, removed, missing,
        (": " + ", ".join(sorted(miss)[:12])) if miss else ""))
    return by_id


# ------------------------------------------------------------------ shields

_shield = {}


def shield_material():
    m = _shield.get("mat")
    if m:
        return m
    m = bpy.data.materials.new("Shield")
    m.use_nodes = True
    N = m.node_tree.nodes
    L = m.node_tree.links
    N.clear()
    out = N.new("ShaderNodeOutputMaterial")
    out.location = (600, 0)
    attr = N.new("ShaderNodeAttribute")
    attr.attribute_type = "OBJECT"
    attr.attribute_name = "fx_power"
    lw = N.new("ShaderNodeLayerWeight")
    lw.inputs["Blend"].default_value = 0.25
    em = N.new("ShaderNodeEmission")
    em.inputs["Color"].default_value = (0.35, 0.6, 1.0, 1)
    rim = _m(N, L, "POWER", lw.outputs["Facing"], 3.0, None, (-200, -100))
    st = _m(N, L, "MULTIPLY", rim, attr.outputs["Fac"], None, (0, -100))
    st2 = _m(N, L, "MULTIPLY", st, 1.6, None, (100, -100))
    L.new(st2, em.inputs["Strength"])
    tr = N.new("ShaderNodeBsdfTransparent")
    add = N.new("ShaderNodeAddShader")
    add.location = (400, 0)
    L.new(tr.outputs[0], add.inputs[0])
    L.new(em.outputs[0], add.inputs[1])
    L.new(add.outputs[0], out.inputs["Surface"])
    set_blend(m)
    _shield["mat"] = m
    return m


def build_shield(u, arm, blob, frame_end, coll):
    me = _shield.get("mesh")
    if me is None:
        import bmesh
        bm = bmesh.new()
        bmesh.ops.create_icosphere(bm, subdivisions=4, radius=1.0)
        me = bpy.data.meshes.new("shield")
        bm.to_mesh(me)
        bm.free()
        for p in me.polygons:
            p.use_smooth = True
        me.materials.append(shield_material())
        _shield["mesh"] = me
    ob = bpy.data.objects.new(u["n"] + "_shield", me)
    coll.objects.link(ob)
    ob.parent = arm
    r = u["shr"]
    ob.scale = (r, r, r)
    ob.location = (0, 0, r * 0.15)
    ob.visible_shadow = False
    act = new_action(ob, ob.name)
    apply_scalar(blob, act, ob, "fx_power", u["sh"], 0, "shield")
    end = u["e"] if u["e"] >= 0 else None
    key_visibility(act, ob, u["s"], end, frame_end)


# ------------------------------------------------------------------ nano

def build_nano(man, blob, frame_end, root, units, features):
    items = man.get("nano") or []
    if not items:
        return
    import bmesh
    bm = bmesh.new()
    bmesh.ops.create_cone(bm, cap_ends=False, segments=6, radius1=0.015, radius2=0.06, depth=1.0)
    for v in bm.verts:
        v.co.z += 0.5
    # cone along +Z from 0..1, rotate to +Y (Stretch To aims Y)
    import mathutils
    bmesh.ops.rotate(bm, verts=bm.verts, cent=(0, 0, 0), matrix=mathutils.Matrix.Rotation(-math.pi / 2, 3, "X"))
    me = bpy.data.meshes.new("nano_beam")
    bm.to_mesh(me)
    bm.free()
    mats = {}
    coll = bpy.data.collections.new("Nano")
    root.children.link(coll)
    n = 0
    for it in items:
        b = units.get(it["b"])
        tgt = units.get(it["t"]) if it.get("t") else features.get(it.get("f", -1))
        if b is None or tgt is None:
            continue
        key = tuple(round(c, 2) for c in it["c"])
        mat = mats.get(key)
        if mat is None:
            mat = fx_material("Nano %s" % it["k"], it["c"], 2.5, "beam")
            mats[key] = mat
        ob = bpy.data.objects.new("nano_%s" % it["k"], me)
        if not me.materials:
            me.materials.append(mat)
        ob.material_slots[0].link = "OBJECT"
        ob.material_slots[0].material = mat
        coll.objects.link(ob)
        ob.visible_shadow = False
        ob.parent = b
        bone = it.get("p")
        if bone and bone in b.pose.bones:
            ob.parent_type = "BONE"
            ob.parent_bone = bone
            ob.location = (0, -b.data.bones[bone].length, 0)
        else:
            ob.location = (0, 0, 1.0)
        c = ob.constraints.new("STRETCH_TO")
        c.target = tgt
        if tgt.type == "ARMATURE" and len(tgt.data.bones):
            c.subtarget = tgt.data.bones[0].name
        c.rest_length = 1.0
        c.volume = "NO_VOLUME"
        act = new_action(ob, ob.name)
        key_visibility(act, ob, it["s"], it["e"], frame_end)
        n += 1
    log("nano beams: %d" % n)


# ------------------------------------------------------------------ camera

def setup_camera(man, sc):
    cam_info = man.get("camera")
    if not cam_info:
        return
    from mathutils import Vector
    tgt = Vector(cam_info["target"])
    r = max(cam_info["radius"], 15.0)
    empty = bpy.data.objects.new("Camera Target", None)
    empty.empty_display_type = "SPHERE"
    empty.empty_display_size = r * 0.1
    empty.location = tgt
    sc.collection.objects.link(empty)
    cd = bpy.data.cameras.new("Replay Camera")
    cd.lens = 35
    cd.clip_start = 0.1
    cd.clip_end = 20000
    cam = bpy.data.objects.new("Replay Camera", cd)
    sc.collection.objects.link(cam)
    d = r * 1.6
    cam.location = tgt + Vector((-0.45, -0.85, 0.6)).normalized() * d
    tc = cam.constraints.new("TRACK_TO")
    tc.target = empty
    tc.track_axis = "TRACK_NEGATIVE_Z"
    tc.up_axis = "UP_Y"
    cd.dof.focus_object = empty
    sc.camera = cam
    # the map export may have its own camera; keep it but make ours active
    log("camera framing (%.0f, %.0f, %.0f) r=%.0f" % (tgt.x, tgt.y, tgt.z, r))


# ------------------------------------------------------------------ main

def main():
    argv = sys.argv[sys.argv.index("--") + 1:]
    man_path, map_blend, out = argv[0], argv[1], argv[2]
    with open(man_path) as f:
        man = json.load(f)
    if map_blend and map_blend != "-":
        bpy.ops.wm.open_mainfile(filepath=map_blend)
    sc = bpy.context.scene
    blob = Blob(man["blob"])
    interp = INTERP.get(man.get("interp", "LINEAR"), 1)
    frame_end = man["frame_end"]
    sc.render.fps = man["fps"]
    sc.render.fps_base = 1.0
    sc.frame_start = 1
    sc.frame_end = frame_end
    # timing/geometry info, used to export cameras for game-rendered videos
    sc["barex_game_first"] = man["game_first"]
    sc["barex_step"] = man["step"]
    sc["barex_scale"] = man["scale"]
    sc["barex_map_x"] = man.get("map_x", 0)
    sc["barex_map_z"] = man.get("map_z", 0)

    # ---- prototypes
    protos = {}
    for name, d in sorted(man["defs"].items()):
        p = load_def(name, d["blend"])
        if p is None:
            log("warning: no model objects in", d["blend"])
            continue
        protos[name] = p
    log("loaded %d unit types" % len(protos))
    teammat = team_materials(protos, man["teams"])

    root = bpy.data.collections.new("Replay")
    sc.collection.children.link(root)
    team_coll = {}
    for tid, t in sorted(man["teams"].items(), key=lambda kv: int(kv[0])):
        c = bpy.data.collections.new("Team %s %s" % (tid, t.get("name", "")))
        root.children.link(c)
        team_coll[tid] = c

    n_keys = 0
    unit_objs = {}
    for i, u in enumerate(man["units"]):
        p = protos.get(u["d"])
        if p is None:
            continue
        tid = str(u["t"])
        coll = team_coll.get(tid, root)
        arm = p["arm"].copy()
        arm.name = u["n"]
        mesh = p["mesh"].copy()
        mesh.name = u["n"] + "_mesh"
        coll.objects.link(arm)
        coll.objects.link(mesh)
        unit_objs[u["n"]] = arm
        mesh.parent = arm
        for m in mesh.modifiers:
            if m.type == "ARMATURE":
                m.object = arm
        for slot in mesh.material_slots:
            if slot.material is not None:
                mat = teammat(slot.material, tid)
                slot.link = "OBJECT"
                slot.material = mat
        arm["bar_unit"] = u["d"]
        arm["bar_unit_id"] = u["id"]
        arm["bar_team"] = u["t"]
        arm.rotation_mode = "QUATERNION"
        for pb in arm.pose.bones:
            pb.rotation_mode = "QUATERNION"
        act = new_action(arm, u["n"])
        apply_channel(blob, act, arm, arm, "location", u["l"], 3, interp, "object")
        apply_channel(blob, act, arm, arm, "rotation_quaternion", u["r"], 4, interp, "object")
        for b in u.get("b", []):
            pb = arm.pose.bones.get(b["b"])
            if pb is None:
                continue
            apply_channel(blob, act, arm, pb, "location", b.get("l"), 3, interp, b["b"])
            if b.get("r") is not None:
                pb.rotation_mode = "YXZ"
            apply_channel(blob, act, arm, pb, "rotation_euler", b.get("r"), 3, interp, b["b"])
        end = u["e"] if u["e"] >= 0 else None
        key_visibility(act, arm, u["s"], end, frame_end)
        # team changes (units given/captured): one mesh per owner, swapped
        # by visibility
        segs = [(u["s"], tid)]
        for f_chg, t_chg in u.get("tc") or []:
            segs.append((f_chg, str(t_chg)))
        mact = new_action(mesh, u["n"] + "_mesh")
        seg_end = (segs[1][0] - 1) if len(segs) > 1 else end
        key_visibility(mact, mesh, u["s"], seg_end, frame_end)
        for si in range(1, len(segs)):
            f_chg, t_chg = segs[si]
            m2 = p["mesh"].copy()
            m2.name = "%s_mesh_team%s" % (u["n"], t_chg)
            team_coll.get(t_chg, coll).objects.link(m2)
            m2.parent = arm
            for m in m2.modifiers:
                if m.type == "ARMATURE":
                    m.object = arm
            for slot in m2.material_slots:
                if slot.material is not None:
                    base = slot.material
                    slot.link = "OBJECT"
                    slot.material = teammat(base, t_chg)
            m2["barex_height"] = p["height"]
            m2["barex_build"] = 1.0
            m2["barex_cloak"] = 0.0
            a2 = new_action(m2, m2.name)
            e2 = (segs[si + 1][0] - 1) if si + 1 < len(segs) else end
            key_visibility(a2, m2, f_chg, e2, frame_end)
        mesh["barex_height"] = p["height"]
        mesh["barex_build"] = 1.0
        apply_scalar(blob, mact, mesh, "barex_build", u.get("bp"), 1, "build")
        if u.get("sh") is not None and u.get("shr"):
            build_shield(u, arm, blob, frame_end, coll)
        mesh["barex_cloak"] = 0.0
        apply_scalar(blob, mact, mesh, "barex_cloak", u.get("ck"), 1, "cloak")
        if hasattr(act, "fcurves"):
            try:
                n_keys += sum(len(fc.keyframe_points) for fc in act.fcurves)
            except Exception:
                pass
        if i % 200 == 0:
            log("units %d/%d" % (i, len(man["units"])))
    log("built %d units" % len(man["units"]))
    build_fx(man, blob, interp, frame_end, root)
    feats = build_features(man, blob, interp, frame_end, root)
    build_nano(man, blob, frame_end, root, unit_objs, feats or {})

    setup_camera(man, sc)
    sc.frame_set(1)
    bpy.context.preferences.filepaths.save_version = 0
    bpy.ops.wm.save_as_mainfile(filepath=out, compress=False)
    log("saved", out)


main()
