# barex Blender scene builder.
#
# Run by barex as:
#   blender --background --factory-startup --python-exit-code 3 \
#           --python builder.py -- manifest.json [manifest2.json ...]
#
# Reads the JSON manifest + binary blob produced by the Go side and
# writes a .blend file. Supports Blender 4.2 LTS and newer (tested with
# the 4.2 and 5.x Python APIs).

import json
import math
import os
import sys
import time

import bpy
import numpy as np

BV = bpy.app.version


def log(*a):
    print("[BAR-Extractor]", *a, flush=True)


# ------------------------------------------------------------------ blob

class Blob:
    def __init__(self, path):
        self.path = path
        self.data = np.memmap(path, dtype=np.uint8, mode="r") if os.path.getsize(path) > 0 else np.zeros(0, np.uint8)

    def get(self, ref):
        if ref is None:
            return None
        dt = {"f32": np.float32, "u32": np.uint32, "i32": np.int32, "u8": np.uint8}[ref["type"]]
        n = ref["count"]
        off = ref["off"]
        size = np.dtype(dt).itemsize
        return np.frombuffer(self.data[off:off + n * size].tobytes(), dtype=dt, count=n)


# ------------------------------------------------------------------ helpers

def clear_scene():
    for coll in (bpy.data.objects, bpy.data.meshes, bpy.data.materials, bpy.data.images,
                 bpy.data.armatures, bpy.data.actions, bpy.data.cameras, bpy.data.lights,
                 bpy.data.node_groups):
        for item in list(coll):
            try:
                coll.remove(item)
            except Exception:
                pass
    for c in list(bpy.data.collections):
        bpy.data.collections.remove(c)


def eevee_engine_name():
    items = bpy.types.RenderSettings.bl_rna.properties["engine"].enum_items.keys()
    if "BLENDER_EEVEE_NEXT" in items:
        return "BLENDER_EEVEE_NEXT"
    return "BLENDER_EEVEE"


def new_socket(group, name, in_out, socket_type, default=None, minv=None, maxv=None):
    s = group.interface.new_socket(name=name, in_out=in_out, socket_type=socket_type)
    if default is not None and hasattr(s, "default_value"):
        try:
            s.default_value = default
        except Exception:
            pass
    if minv is not None and hasattr(s, "min_value"):
        s.min_value = minv
    if maxv is not None and hasattr(s, "max_value"):
        s.max_value = maxv
    return s


def principled_input(node, *names):
    for n in names:
        if n in node.inputs:
            return node.inputs[n]
    raise KeyError(names)


# ------------------------------------------------------------------ node groups

def team_color_group(rgb):
    name = "BAR Team Color"
    g = bpy.data.node_groups.get(name)
    if g:
        return g
    g = bpy.data.node_groups.new(name, "ShaderNodeTree")
    new_socket(g, "Color", "OUTPUT", "NodeSocketColor")
    out = g.nodes.new("NodeGroupOutput")
    out.location = (300, 0)
    c = g.nodes.new("ShaderNodeRGB")
    c.name = c.label = "Team Color"
    c.outputs[0].default_value = (rgb[0], rgb[1], rgb[2], 1.0)
    c.location = (0, 0)
    g.links.new(c.outputs[0], out.inputs[0])
    return g


def emission_group(strength):
    """Shared emission multiplier: one value drives every unit material."""
    name = "BAR Emission"
    g = bpy.data.node_groups.get(name)
    if g:
        return g
    g = bpy.data.node_groups.new(name, "ShaderNodeTree")
    new_socket(g, "Strength", "OUTPUT", "NodeSocketFloat")
    out = g.nodes.new("NodeGroupOutput")
    out.location = (300, 0)
    v = g.nodes.new("ShaderNodeValue")
    v.name = v.label = "Emission Strength"
    v.outputs[0].default_value = strength
    g.links.new(v.outputs[0], out.inputs[0])
    return g


def unit_shader_group():
    """Recreates BAR's unit shading (cus_gl4.frag.glsl) with a Principled
    BSDF: tex1.rgb albedo with team colour mixed by tex1.a, tex2.r
    emission, tex2.g metalness, tex2.b roughness, tex2.a alpha (clip at
    0.5), tangent-space normal map and per-vertex baked AO."""
    name = "BAR Unit Shader"
    g = bpy.data.node_groups.get(name)
    if g:
        return g
    g = bpy.data.node_groups.new(name, "ShaderNodeTree")
    new_socket(g, "BSDF", "OUTPUT", "NodeSocketShader")
    new_socket(g, "Color", "INPUT", "NodeSocketColor", (0.8, 0.8, 0.8, 1.0))
    new_socket(g, "Team Mask", "INPUT", "NodeSocketFloat", 0.0, 0.0, 1.0)
    new_socket(g, "Other", "INPUT", "NodeSocketColor", (0.0, 0.0, 0.6, 1.0))
    new_socket(g, "Alpha", "INPUT", "NodeSocketFloat", 1.0, 0.0, 1.0)
    new_socket(g, "Normal Map", "INPUT", "NodeSocketColor", (0.5, 0.5, 1.0, 1.0))
    new_socket(g, "AO", "INPUT", "NodeSocketFloat", 1.0, 0.0, 1.0)
    new_socket(g, "Team Color", "INPUT", "NodeSocketColor", (0.0, 0.33, 1.0, 1.0))
    new_socket(g, "AO Strength", "INPUT", "NodeSocketFloat", 1.0, 0.0, 1.0)
    new_socket(g, "Emission Strength", "INPUT", "NodeSocketFloat", 1.0, 0.0, 100.0)
    new_socket(g, "Normal Strength", "INPUT", "NodeSocketFloat", 1.0, 0.0, 10.0)
    new_socket(g, "Use Normal Map", "INPUT", "NodeSocketFloat", 1.0, 0.0, 1.0)
    new_socket(g, "Gamma", "INPUT", "NodeSocketFloat", 2.2, 1.0, 3.0)

    N = g.nodes
    L = g.links
    gin = N.new("NodeGroupInput")
    gin.location = (-1200, 0)
    gout = N.new("NodeGroupOutput")
    gout.location = (700, 0)

    # albedo = mix(tex1.rgb, team, tex1.a) in display space, then linearize
    mix = N.new("ShaderNodeMix")
    mix.data_type = "RGBA"
    mix.blend_type = "MIX"
    mix.location = (-900, 300)
    L.new(gin.outputs["Team Mask"], mix.inputs[0])
    L.new(gin.outputs["Color"], mix.inputs[6])
    L.new(gin.outputs["Team Color"], mix.inputs[7])

    gamma = N.new("ShaderNodeGamma")
    gamma.location = (-700, 300)
    L.new(mix.outputs[2], gamma.inputs["Color"])
    L.new(gin.outputs["Gamma"], gamma.inputs["Gamma"])

    # AO factor: mix(1, ao, strength)
    aomix = N.new("ShaderNodeMix")
    aomix.data_type = "FLOAT"
    aomix.location = (-700, 50)
    L.new(gin.outputs["AO Strength"], aomix.inputs[0])
    aomix.inputs[2].default_value = 1.0
    L.new(gin.outputs["AO"], aomix.inputs[3])

    aomul = N.new("ShaderNodeMix")
    aomul.data_type = "RGBA"
    aomul.blend_type = "MULTIPLY"
    aomul.location = (-450, 250)
    aomul.inputs[0].default_value = 1.0
    L.new(gamma.outputs[0], aomul.inputs[6])
    L.new(aomix.outputs[0], aomul.inputs[7])

    sep = N.new("ShaderNodeSeparateColor")
    sep.location = (-900, -150)
    L.new(gin.outputs["Other"], sep.inputs[0])

    emis = N.new("ShaderNodeMath")
    emis.operation = "MULTIPLY"
    emis.location = (-650, -150)
    L.new(sep.outputs[0], emis.inputs[0])
    L.new(gin.outputs["Emission Strength"], emis.inputs[1])

    # alpha clip at 0.5 like the deferred path (discard < 0.5)
    clip = N.new("ShaderNodeMath")
    clip.operation = "GREATER_THAN"
    clip.location = (-650, -350)
    clip.inputs[1].default_value = 0.4999
    L.new(gin.outputs["Alpha"], clip.inputs[0])

    nmap = N.new("ShaderNodeNormalMap")
    nmap.location = (-650, -550)
    nmap.space = "TANGENT"
    nmap.uv_map = "UVMap"
    nstr = N.new("ShaderNodeMath")
    nstr.operation = "MULTIPLY"
    nstr.location = (-900, -550)
    L.new(gin.outputs["Normal Strength"], nstr.inputs[0])
    L.new(gin.outputs["Use Normal Map"], nstr.inputs[1])
    L.new(nstr.outputs[0], nmap.inputs["Strength"])
    L.new(gin.outputs["Normal Map"], nmap.inputs["Color"])

    bsdf = N.new("ShaderNodeBsdfPrincipled")
    bsdf.location = (100, 0)
    L.new(aomul.outputs[2], principled_input(bsdf, "Base Color"))
    L.new(sep.outputs[1], principled_input(bsdf, "Metallic"))
    L.new(sep.outputs[2], principled_input(bsdf, "Roughness"))
    L.new(clip.outputs[0], principled_input(bsdf, "Alpha"))
    L.new(nmap.outputs[0], principled_input(bsdf, "Normal"))
    L.new(gamma.outputs[0], principled_input(bsdf, "Emission Color", "Emission"))
    L.new(emis.outputs[0], principled_input(bsdf, "Emission Strength"))
    L.new(bsdf.outputs[0], gout.inputs["BSDF"])
    return g


# ------------------------------------------------------------------ images / materials

def load_images(man, out_dir):
    imgs = []
    for im in man.get("images", []):
        path = im["path"]
        try:
            image = bpy.data.images.load(path, check_existing=True)
        except RuntimeError as e:
            log("warning: cannot load image", path, e)
            imgs.append(None)
            continue
        image.name = im["name"]
        try:
            image.colorspace_settings.name = im.get("colorspace", "sRGB")
        except TypeError:
            image.colorspace_settings.name = "Non-Color" if im.get("colorspace") != "sRGB" else "sRGB"
        if im.get("alpha_mode"):
            image.alpha_mode = im["alpha_mode"]
        if man["settings"].get("pack_textures") and im.get("pack", True):
            image.pack()
        else:
            try:
                image.filepath = bpy.path.relpath(path, start=out_dir)
            except ValueError:
                pass
        imgs.append(image)
    return imgs


def image_node(nodes, image, loc, label):
    n = nodes.new("ShaderNodeTexImage")
    n.image = image
    n.location = loc
    n.label = label
    n.interpolation = "Linear"
    return n


def set_material_blend(mat, alpha):
    # Eevee (4.2+): dithered render method handles binary alpha cleanly.
    if hasattr(mat, "surface_render_method"):
        mat.surface_render_method = "DITHERED"
    elif alpha:
        mat.blend_method = "CLIP"
    if alpha and hasattr(mat, "use_transparent_shadow"):
        mat.use_transparent_shadow = True


def make_unit_material(spec, imgs, settings):
    mat = bpy.data.materials.new(spec["name"])
    mat.use_nodes = True
    nt = mat.node_tree
    N = nt.nodes
    L = nt.links
    N.clear()
    out = N.new("ShaderNodeOutputMaterial")
    out.location = (600, 0)
    grp = N.new("ShaderNodeGroup")
    grp.node_tree = unit_shader_group()
    grp.location = (300, 0)
    grp.width = 220
    tc = N.new("ShaderNodeGroup")
    tc.node_tree = team_color_group(settings.get("team_color", (0, 0.33, 1)))
    tc.location = (0, 350)
    L.new(tc.outputs[0], grp.inputs["Team Color"])
    em = N.new("ShaderNodeGroup")
    em.node_tree = emission_group(settings.get("emission_strength") or 6.0)
    em.location = (0, 500)
    L.new(em.outputs[0], grp.inputs["Emission Strength"])
    p = spec.get("params") or {}
    grp.inputs["AO Strength"].default_value = settings.get("ao_strength", 1.0) * p.get("ao_strength", 1.0)

    uv = N.new("ShaderNodeUVMap")
    uv.uv_map = "UVMap"
    uv.location = (-700, 0)
    ci = spec.get("color", -1)
    if ci >= 0 and imgs[ci] is not None:
        n = image_node(N, imgs[ci], (-400, 300), "Color (tex1)")
        L.new(uv.outputs[0], n.inputs[0])
        L.new(n.outputs["Color"], grp.inputs["Color"])
        L.new(n.outputs["Alpha"], grp.inputs["Team Mask"])
    oi = spec.get("other", -1)
    if oi >= 0 and imgs[oi] is not None:
        n = image_node(N, imgs[oi], (-400, 0), "Other (tex2)")
        L.new(uv.outputs[0], n.inputs[0])
        L.new(n.outputs["Color"], grp.inputs["Other"])
        if spec.get("use_alpha"):
            L.new(n.outputs["Alpha"], grp.inputs["Alpha"])
    ni = spec.get("normal", -1)
    if ni >= 0 and imgs[ni] is not None:
        n = image_node(N, imgs[ni], (-400, -300), "Normal")
        L.new(uv.outputs[0], n.inputs[0])
        L.new(n.outputs["Color"], grp.inputs["Normal Map"])
    else:
        grp.inputs["Use Normal Map"].default_value = 0.0
    ao = N.new("ShaderNodeAttribute")
    ao.attribute_name = "AO"
    ao.attribute_type = "GEOMETRY"
    ao.location = (-400, -550)
    L.new(ao.outputs["Fac"], grp.inputs["AO"])
    L.new(grp.outputs[0], out.inputs["Surface"])
    set_material_blend(mat, spec.get("use_alpha"))
    return mat


def _img(N, image, loc, label, extension="REPEAT", interp="Linear"):
    n = N.new("ShaderNodeTexImage")
    n.image = image
    n.location = loc
    n.label = label
    n.extension = extension
    n.interpolation = interp
    return n


def _math(N, op, a=None, b=None, loc=(0, 0), L=None):
    m = N.new("ShaderNodeMath")
    m.operation = op
    m.location = loc
    for i, v in enumerate((a, b)):
        if v is None:
            continue
        if isinstance(v, (int, float)):
            m.inputs[i].default_value = v
        else:
            L.new(v, m.inputs[i])
    return m.outputs[0]


def _vmath(N, op, a=None, b=None, loc=(0, 0), L=None, scale=None):
    m = N.new("ShaderNodeVectorMath")
    m.operation = op
    m.location = loc
    for i, v in enumerate((a, b)):
        if v is None:
            continue
        if isinstance(v, (tuple, list)):
            m.inputs[i].default_value = v
        else:
            L.new(v, m.inputs[i])
    if scale is not None:
        if isinstance(scale, (int, float)):
            m.inputs["Scale"].default_value = scale
        else:
            L.new(scale, m.inputs["Scale"])
    return m.outputs["Vector"] if op != "DOT_PRODUCT" else m.outputs["Value"]


def make_terrain_material(spec, imgs):
    """Recreates Spring's SMF ground shading: tile diffuse + detail
    texture / DNTS splats (diffuse alpha + detail normals), map-wide
    blend normals (detailNormalTex) and specular texture."""
    mat = bpy.data.materials.new(spec["name"])
    mat.use_nodes = True
    nt = mat.node_tree
    N = nt.nodes
    L = nt.links
    N.clear()
    out = N.new("ShaderNodeOutputMaterial")
    out.location = (1600, 0)
    bsdf = N.new("ShaderNodeBsdfPrincipled")
    bsdf.location = (1300, 0)
    L.new(bsdf.outputs[0], out.inputs["Surface"])
    images = spec.get("images", {})
    P = spec.get("params", {})
    W = P.get("map_w", 1.0)
    H = P.get("map_h", 1.0)

    def im(key):
        i = images.get(key, -1)
        return imgs[i] if i is not None and 0 <= i < len(imgs) else None

    uv = N.new("ShaderNodeUVMap")
    uv.uv_map = "UVMap"
    uv.location = (-2200, 0)
    geo = N.new("ShaderNodeNewGeometry")
    geo.location = (-2200, -400)

    def tiled(scale, loc):
        # Spring samples tiled textures at world.xz * scale; reproduce in UV space.
        mp = N.new("ShaderNodeMapping")
        mp.location = loc
        mp.inputs["Scale"].default_value = (W * scale, H * scale, 1.0)
        mp.inputs["Location"].default_value = (0.0, -H * scale, 0.0)
        L.new(uv.outputs[0], mp.inputs[0])
        return mp.outputs[0]

    # --- diffuse (display space) + detail
    dimg = im("diffuse")
    color = None
    if dimg:
        d = _img(N, dimg, (-1500, 600), "Diffuse", "EXTEND")
        L.new(uv.outputs[0], d.inputs[0])
        color = d.outputs["Color"]
    detail = None  # scalar added to diffuse
    normal = geo.outputs["Normal"]

    # map-wide blend normals (tangent space, Spring STN: flip green)
    bn = im("blend_normals")
    if bn:
        n = _img(N, bn, (-1500, -300), "Detail Normals (detailNormalTex)", "EXTEND")
        L.new(uv.outputs[0], n.inputs[0])
        sep = N.new("ShaderNodeSeparateColor")
        sep.location = (-1250, -300)
        L.new(n.outputs["Color"], sep.inputs[0])
        g = _math(N, "SUBTRACT", 1.0, sep.outputs[1], (-1050, -330), L)
        comb = N.new("ShaderNodeCombineColor")
        comb.location = (-900, -300)
        L.new(sep.outputs[0], comb.inputs[0])
        L.new(g, comb.inputs[1])
        L.new(sep.outputs[2], comb.inputs[2])
        nm = N.new("ShaderNodeNormalMap")
        nm.location = (-700, -300)
        nm.uv_map = "UVMap"
        L.new(comb.outputs[0], nm.inputs["Color"])
        mix = N.new("ShaderNodeMix")
        mix.data_type = "VECTOR"
        mix.location = (-450, -300)
        L.new(n.outputs["Alpha"], mix.inputs[0])
        L.new(normal, mix.inputs[4])
        L.new(nm.outputs[0], mix.inputs[5])
        normal = _vmath(N, "NORMALIZE", mix.outputs[1], None, (-250, -300), L)

    distr = im("splat_distr")
    dnts = [im("dnts%d" % k) for k in range(1, 5)]
    if distr and any(dnts):
        dn = _img(N, distr, (-1500, 0), "Splat Distribution", "EXTEND")
        L.new(uv.outputs[0], dn.inputs[0])
        sep = N.new("ShaderNodeSeparateColor")
        sep.location = (-1250, 0)
        L.new(dn.outputs["Color"], sep.inputs[0])
        chans = [sep.outputs[0], sep.outputs[1], sep.outputs[2], dn.outputs["Alpha"]]
        acc_n = None
        acc_a = None
        acc_w = None
        for k in range(4):
            if not dnts[k]:
                continue
            w = _math(N, "MULTIPLY", chans[k], P.get("tex_mult%d" % (k + 1), 1.0), (-1050, 200 - k * 120), L)
            acc_w = w if acc_w is None else _math(N, "ADD", acc_w, w, (-850, 200 - k * 120), L)
            coord = tiled(P.get("tex_scale%d" % (k + 1), 0.02), (-1250, -700 - k * 300))
            t = _img(N, dnts[k], (-1050, -700 - k * 300), "DNTS %d" % (k + 1))
            L.new(coord, t.inputs[0])
            # (rgb*2-1) * w, flip green (STN t-tangent points south)
            v = _vmath(N, "MULTIPLY_ADD", t.outputs["Color"], (2.0, -2.0, 2.0), (-800, -700 - k * 300), L)
            v.node.inputs[2].default_value = (-1.0, 1.0, -1.0)
            vw = _vmath(N, "SCALE", v, None, (-600, -700 - k * 300), L, scale=w)
            acc_n = vw if acc_n is None else _vmath(N, "ADD", acc_n, vw, (-400, -700 - k * 300), L)
            a = _math(N, "MULTIPLY_ADD", t.outputs["Alpha"], 2.0, (-800, -850 - k * 300), L)
            a.node.inputs[2].default_value = -1.0
            aw = _math(N, "MULTIPLY", a, w, (-600, -850 - k * 300), L)
            acc_a = aw if acc_a is None else _math(N, "ADD", acc_a, aw, (-400, -850 - k * 300), L)
        strength = _math(N, "MINIMUM", acc_w, 1.0, (-200, -650), L)
        # tangent vector -> colour for the normal map node
        nvec = _vmath(N, "NORMALIZE", acc_n, None, (-200, -800), L)
        col = _vmath(N, "MULTIPLY_ADD", nvec, (0.5, 0.5, 0.5), (0, -800), L)
        col.node.inputs[2].default_value = (0.5, 0.5, 0.5)
        nm = N.new("ShaderNodeNormalMap")
        nm.location = (200, -800)
        nm.uv_map = "UVMap"
        L.new(col, nm.inputs["Color"])
        mix = N.new("ShaderNodeMix")
        mix.data_type = "VECTOR"
        mix.location = (400, -650)
        L.new(strength, mix.inputs[0])
        L.new(normal, mix.inputs[4])
        L.new(nm.outputs[0], mix.inputs[5])
        normal = _vmath(N, "NORMALIZE", mix.outputs[1], None, (600, -650), L)
        if P.get("dnts_diffuse_alpha"):
            detail = _math(N, "MINIMUM", _math(N, "MAXIMUM", acc_a, -1.0, (-200, -950), L), 1.0, (0, -950), L)
    elif im("splat_detail") and distr:
        dn = _img(N, distr, (-1500, 0), "Splat Distribution", "EXTEND")
        L.new(uv.outputs[0], dn.inputs[0])
        sep = N.new("ShaderNodeSeparateColor")
        sep.location = (-1250, 0)
        L.new(dn.outputs["Color"], sep.inputs[0])
        chans = [sep.outputs[0], sep.outputs[1], sep.outputs[2], dn.outputs["Alpha"]]
        acc = None
        for k in range(4):
            coord = tiled(P.get("tex_scale%d" % (k + 1), 0.02), (-1250, -700 - k * 300))
            t = _img(N, im("splat_detail"), (-1050, -700 - k * 300), "Splat Detail %d" % (k + 1))
            L.new(coord, t.inputs[0])
            sp = N.new("ShaderNodeSeparateColor")
            sp.location = (-800, -700 - k * 300)
            L.new(t.outputs["Color"], sp.inputs[0])
            ch = sp.outputs[k] if k < 3 else t.outputs["Alpha"]
            v = _math(N, "MULTIPLY_ADD", ch, 2.0, (-600, -700 - k * 300), L)
            v.node.inputs[2].default_value = -1.0
            w = _math(N, "MULTIPLY", chans[k], P.get("tex_mult%d" % (k + 1), 1.0), (-450, -700 - k * 300), L)
            vw = _math(N, "MULTIPLY", v, w, (-300, -700 - k * 300), L)
            acc = vw if acc is None else _math(N, "ADD", acc, vw, (-150, -700 - k * 300), L)
        detail = acc
    elif im("detail"):
        coord = tiled(0.02, (-1250, -700))
        t = _img(N, im("detail"), (-1050, -700), "Detail")
        L.new(coord, t.inputs[0])
        bw = N.new("ShaderNodeRGBToBW")
        bw.location = (-800, -700)
        L.new(t.outputs["Color"], bw.inputs[0])
        v = _math(N, "MULTIPLY_ADD", bw.outputs[0], 2.0, (-600, -700), L)
        v.node.inputs[2].default_value = -1.0
        detail = v

    if color is not None:
        if detail is not None:
            add = N.new("ShaderNodeMix")
            add.data_type = "RGBA"
            add.blend_type = "ADD"
            add.location = (700, 500)
            add.inputs[0].default_value = 1.0
            add.clamp_result = True
            L.new(color, add.inputs[6])
            L.new(detail, add.inputs[7])
            color = add.outputs[2]
        V = spec.get("vectors") or {}
        if P.get("water") and V.get("water_absorb"):
            # Spring SMF_WATER_ABSORPTION: base - absorb * depth, clamped to
            # mincolor, faded in over the first 10 elmos of depth
            sc_ = P.get("scale", 0.1)
            depth = _math(N, "MULTIPLY", None, None, (300, 900), L)
            sepz = N.new("ShaderNodeSeparateXYZ")
            sepz.location = (100, 900)
            L.new(geo.outputs["Position"], sepz.inputs[0])
            L.new(sepz.outputs[2], depth.node.inputs[0])
            depth.node.inputs[1].default_value = -1.0 / sc_
            depth = _math(N, "MAXIMUM", depth, 0.0, (450, 900), L)
            ab, ba, mn = V["water_absorb"], V["water_base"], V["water_min"]
            tint = _vmath(N, "MULTIPLY_ADD", None, None, (600, 900), L)
            L.new(depth, tint.node.inputs[0])  # vector <- float broadcast
            tint.node.inputs[1].default_value = (-ab[0], -ab[1], -ab[2])
            tint.node.inputs[2].default_value = (ba[0], ba[1], ba[2])
            tint = _vmath(N, "MAXIMUM", tint, (mn[0], mn[1], mn[2]), (750, 900), L)
            alpha = _math(N, "MULTIPLY", depth, 0.1, (600, 750), L)
            alpha = _math(N, "MINIMUM", alpha, 1.0, (750, 750), L)
            mix = N.new("ShaderNodeMix")
            mix.data_type = "RGBA"
            mix.blend_type = "MULTIPLY"
            mix.location = (850, 650)
            L.new(alpha, mix.inputs[0])
            L.new(color, mix.inputs[6])
            L.new(tint, mix.inputs[7])
            color = mix.outputs[2]
        gam = N.new("ShaderNodeGamma")
        gam.location = (950, 500)
        gam.inputs["Gamma"].default_value = P.get("gamma", 2.2)
        L.new(color, gam.inputs["Color"])
        L.new(gam.outputs[0], principled_input(bsdf, "Base Color"))
    L.new(normal, principled_input(bsdf, "Normal"))

    spec_img = im("specular")
    if spec_img:
        s = _img(N, spec_img, (400, 100), "Specular", "EXTEND")
        L.new(uv.outputs[0], s.inputs[0])
        bw = N.new("ShaderNodeRGBToBW")
        bw.location = (700, 150)
        L.new(s.outputs["Color"], bw.inputs[0])
        L.new(bw.outputs[0], principled_input(bsdf, "Specular IOR Level", "Specular"))
        # Blinn-Phong exponent (alpha * 16) -> roughness sqrt(2 / (n + 2))
        n = _math(N, "MULTIPLY_ADD", s.outputs["Alpha"], 16.0, (700, 0), L)
        n.node.inputs[2].default_value = 2.0
        r = _math(N, "DIVIDE", 2.0, n, (850, 0), L)
        r = _math(N, "SQRT", r, None, (1000, 0), L)
        L.new(r, principled_input(bsdf, "Roughness"))
    else:
        principled_input(bsdf, "Roughness").default_value = 0.85
        principled_input(bsdf, "Specular IOR Level", "Specular").default_value = 0.2
    return mat


def make_water_material(spec):
    """Water surface at height 0: glossy, slightly transparent plane;
    depth colouring happens in the terrain material like in Spring."""
    mat = bpy.data.materials.new(spec["name"])
    mat.use_nodes = True
    N = mat.node_tree.nodes
    L = mat.node_tree.links
    N.clear()
    out = N.new("ShaderNodeOutputMaterial")
    out.location = (600, 0)
    v = spec.get("vectors", {})
    p = spec.get("params", {})
    surf = v.get("surface", [0.75, 0.8, 0.85])
    bsdf = N.new("ShaderNodeBsdfPrincipled")
    bsdf.location = (200, 100)
    principled_input(bsdf, "Base Color").default_value = (surf[0] * 0.15, surf[1] * 0.15, surf[2] * 0.15, 1)
    principled_input(bsdf, "Roughness").default_value = 0.04
    principled_input(bsdf, "IOR").default_value = 1.333
    principled_input(bsdf, "Specular IOR Level", "Specular").default_value = 0.5
    # fresnel-weighted opacity: transparent when looking down, reflective at grazing angles
    fres = N.new("ShaderNodeFresnel")
    fres.location = (-200, 300)
    fres.inputs["IOR"].default_value = 1.333
    a = p.get("alpha", 0.3)
    mr = N.new("ShaderNodeMapRange")
    mr.location = (0, 300)
    mr.inputs["To Min"].default_value = max(0.15, a)
    mr.inputs["To Max"].default_value = 1.0
    L.new(fres.outputs[0], mr.inputs[0])
    L.new(mr.outputs[0], principled_input(bsdf, "Alpha"))
    noise = N.new("ShaderNodeTexNoise")
    noise.location = (-400, -100)
    noise.inputs["Scale"].default_value = 60.0
    noise.inputs["Detail"].default_value = 6.0
    bump = N.new("ShaderNodeBump")
    bump.location = (-150, -100)
    bump.inputs["Strength"].default_value = 0.04
    L.new(noise.outputs["Fac"], bump.inputs["Height"])
    L.new(bump.outputs["Normal"], principled_input(bsdf, "Normal"))
    L.new(bsdf.outputs[0], out.inputs["Surface"])
    if hasattr(mat, "surface_render_method"):
        mat.surface_render_method = "BLENDED"
    else:
        mat.blend_method = "BLEND"
    return mat


def make_materials(man, imgs):
    mats = []
    for spec in man.get("materials", []):
        kind = spec.get("kind", "unit")
        if kind == "unit":
            mats.append(make_unit_material(spec, imgs, man["settings"]))
        elif kind == "terrain":
            mats.append(make_terrain_material(spec, imgs))
        elif kind == "water":
            mats.append(make_water_material(spec))
        else:
            m = bpy.data.materials.new(spec["name"])
            m.use_nodes = True
            b = m.node_tree.nodes.get("Principled BSDF")
            col = (spec.get("vectors") or {}).get("color")
            if b is not None and col:
                principled_input(b, "Base Color").default_value = (col[0], col[1], col[2], 1)
                principled_input(b, "Roughness").default_value = (spec.get("params") or {}).get("roughness", 0.8)
            mats.append(m)
    return mats


# ------------------------------------------------------------------ meshes

def build_mesh(spec, blob, mats):
    me = bpy.data.meshes.new(spec["name"])
    if spec.get("grid"):
        return build_grid_mesh(me, spec, blob, mats)
    pos = blob.get(spec["positions"])
    tris = blob.get(spec["triangles"])
    nv = len(pos) // 3
    nt = len(tris) // 3
    me.vertices.add(nv)
    me.vertices.foreach_set("co", pos)
    me.loops.add(nt * 3)
    me.loops.foreach_set("vertex_index", tris.astype(np.int32))
    me.polygons.add(nt)
    me.polygons.foreach_set("loop_start", np.arange(0, nt * 3, 3, dtype=np.int32))
    if BV < (4, 0, 0):
        me.polygons.foreach_set("loop_total", np.full(nt, 3, dtype=np.int32))
    if spec.get("corner_uv"):
        uv = me.uv_layers.new(name="UVMap")
        uv.data.foreach_set("uv", blob.get(spec["corner_uv"]))
    if spec.get("corner_ao"):
        a = me.attributes.new("AO", "FLOAT", "CORNER")
        a.data.foreach_set("value", blob.get(spec["corner_ao"]))
    for mi in spec.get("materials", []):
        if 0 <= mi < len(mats):
            me.materials.append(mats[mi])
    if spec.get("face_material"):
        me.polygons.foreach_set("material_index", blob.get(spec["face_material"]).astype(np.int32))
    me.update(calc_edges=True)
    me.validate(clean_customdata=False)
    if spec.get("smooth", True):
        me.polygons.foreach_set("use_smooth", np.ones(len(me.polygons), dtype=bool))
    if spec.get("corner_normals") and len(me.loops) == nt * 3:
        n = blob.get(spec["corner_normals"]).reshape(-1, 3)
        if BV < (4, 1, 0):
            me.use_auto_smooth = True
        me.normals_split_custom_set(n.tolist())
    me.update()
    return me


def build_grid_mesh(me, spec, blob, mats):
    g = spec["grid"]
    w, h, sp = g["w"], g["h"], g["spacing"]
    heights = blob.get(g["heights"]).astype(np.float32)
    xs = np.arange(w, dtype=np.float32) * sp
    ys = -np.arange(h, dtype=np.float32) * sp  # rows go "south" = -Y
    X, Y = np.meshgrid(xs, ys)
    co = np.stack([X.ravel(), Y.ravel(), heights], axis=1).astype(np.float32)
    me.vertices.add(w * h)
    me.vertices.foreach_set("co", co.ravel())
    # quads
    ix = np.arange(w - 1)
    iy = np.arange(h - 1)
    IX, IY = np.meshgrid(ix, iy)
    a = (IY * w + IX).ravel()
    # counter-clockwise seen from +Z (rows go -Y); first vertex chosen so the
    # quad's v0-v2 split matches the engine's terrain triangulation
    quads = np.stack([a + w, a + w + 1, a + 1, a], axis=1).astype(np.int32)
    nq = len(quads)
    me.loops.add(nq * 4)
    me.loops.foreach_set("vertex_index", quads.ravel())
    me.polygons.add(nq)
    me.polygons.foreach_set("loop_start", np.arange(0, nq * 4, 4, dtype=np.int32))
    if BV < (4, 0, 0):
        me.polygons.foreach_set("loop_total", np.full(nq, 4, dtype=np.int32))
    # UVs: map whole terrain to 0..1 (v=1 at north edge)
    u = (np.arange(w, dtype=np.float32) / (w - 1))
    v = 1.0 - (np.arange(h, dtype=np.float32) / (h - 1))
    U, V = np.meshgrid(u, v)
    uvv = np.stack([U.ravel(), V.ravel()], axis=1)
    uv = me.uv_layers.new(name="UVMap")
    uv.data.foreach_set("uv", uvv[quads.ravel()].ravel())
    for mi in spec.get("materials", []):
        if 0 <= mi < len(mats):
            me.materials.append(mats[mi])
    me.update(calc_edges=True)
    me.polygons.foreach_set("use_smooth", np.ones(nq, dtype=bool))
    me.update()
    return me


# ------------------------------------------------------------------ armature / animation

def build_armature(obj, spec):
    arm = obj.data
    bpy.context.view_layer.objects.active = obj
    obj.select_set(True)
    bpy.ops.object.mode_set(mode="EDIT")
    ebs = []
    for b in spec["bones"]:
        eb = arm.edit_bones.new(b["name"])
        eb.head = b["head"]
        eb.tail = b["tail"]
        eb.roll = 0.0
        eb.use_deform = b.get("deform", True)
        ebs.append(eb)
    for eb, b in zip(ebs, spec["bones"]):
        if b["parent"] >= 0:
            eb.parent = ebs[b["parent"]]
            eb.use_connect = False
    bpy.ops.object.mode_set(mode="OBJECT")
    obj.select_set(False)
    for pb in obj.pose.bones:
        pb.rotation_mode = "YXZ"
    arm.display_type = "OCTAHEDRAL"
    if hasattr(arm, "show_names"):
        arm.show_names = False


def ensure_fcurve(action, obj, data_path, index, group):
    if hasattr(action, "fcurve_ensure_for_datablock"):
        return action.fcurve_ensure_for_datablock(obj, data_path, index=index, group_name=group)
    fc = action.fcurves.find(data_path, index=index)
    if fc is None:
        fc = action.fcurves.new(data_path, index=index, action_group=group)
    return fc


INTERP = {"CONSTANT": 0, "LINEAR": 1, "BEZIER": 2}


def build_actions(obj, actions, blob, fps):
    if not actions:
        return []
    ad = obj.animation_data_create()
    made = []
    for a in actions:
        act = bpy.data.actions.new(a["name"])
        act.use_fake_user = True
        ad.action = act
        if hasattr(ad, "action_slot") and ad.action_slot is None and hasattr(act, "slots"):
            try:
                slot = act.slots.new(id_type="OBJECT", name=obj.name)
                ad.action_slot = slot
            except Exception:
                pass
        for c in a["curves"]:
            path = 'pose.bones["%s"].%s' % (c["bone"].replace('"', '\\"'), c["path"])
            fc = ensure_fcurve(act, obj, path, c["index"], c["bone"])
            keys = blob.get(c["keys"])
            n = len(keys) // 2
            fc.keyframe_points.add(n)
            fc.keyframe_points.foreach_set("co", keys)
            ip = INTERP.get(c.get("interp", "LINEAR"), 1)
            fc.keyframe_points.foreach_set("interpolation", np.full(n, ip, dtype=np.int32))
            fc.update()
            if a.get("cyclic"):
                m = fc.modifiers.new("CYCLES")
                if c.get("cycle_offset"):
                    m.mode_before = "REPEAT_OFFSET"
                    m.mode_after = "REPEAT_OFFSET"
        act.use_frame_range = True
        act.frame_start = a["frame_start"]
        act.frame_end = max(a["frame_end"], a["frame_start"] + 1)
        if hasattr(act, "use_cyclic"):
            act.use_cyclic = bool(a.get("cyclic"))
        made.append(act)
    # keep every action reachable from the NLA editor (muted tracks)
    for act in made:
        try:
            tr = ad.nla_tracks.new()
            tr.name = act.name
            st = tr.strips.new(act.name, int(act.frame_start), act)
            if hasattr(st, "action_slot") and hasattr(ad, "action_slot") and ad.action_slot is not None:
                try:
                    st.action_slot = ad.action_slot
                except Exception:
                    pass
            tr.mute = True
            tr.lock = False
        except Exception as e:
            log("nla:", e)
    return made


# ------------------------------------------------------------------ objects

def get_collection(name, colls):
    if not name:
        return bpy.context.scene.collection
    return colls.get(name, bpy.context.scene.collection)


def apply_props(obj, props):
    for k, v in (props or {}).items():
        if v is None:
            continue
        try:
            obj[k] = v
        except Exception:
            obj[k] = str(v)


def build_objects(man, blob, mats, colls):
    objs = {}
    fps = man["settings"].get("fps", 30)
    pending_parent = []
    actions_by_obj = {}
    for spec in man.get("objects", []):
        kind = spec["kind"]
        coll = get_collection(spec.get("collection"), colls)
        if kind == "mesh":
            me = build_mesh(spec["mesh"], blob, mats)
            obj = bpy.data.objects.new(spec["name"], me)
            coll.objects.link(obj)
            for vg in spec["mesh"].get("vertex_groups", []):
                g = obj.vertex_groups.new(name=vg["name"])
                idx = blob.get(vg["indices"]).tolist()
                if idx:
                    g.add(idx, 1.0, "REPLACE")
        elif kind == "armature":
            ad = bpy.data.armatures.new(spec["armature"]["name"])
            obj = bpy.data.objects.new(spec["name"], ad)
            coll.objects.link(obj)
            build_armature(obj, spec["armature"])
            obj.show_in_front = False
        elif kind == "empty":
            obj = bpy.data.objects.new(spec["name"], None)
            obj.empty_display_type = spec.get("empty_type") or "PLAIN_AXES"
            obj.empty_display_size = spec.get("empty_size") or 1.0
            coll.objects.link(obj)
        elif kind == "instance":
            obj = bpy.data.objects.new(spec["name"], None)
            obj.instance_type = "COLLECTION"
            obj.instance_collection = colls.get(spec["instance"])
            obj.empty_display_size = spec.get("empty_size") or 1.0
            coll.objects.link(obj)
        elif kind == "instances":
            build_instances(spec, blob, colls, coll)
            continue
        elif kind == "light":
            ld = bpy.data.lights.new(spec["name"], spec.get("light_type") or "SUN")
            c = spec.get("light_color") or (1, 1, 1)
            ld.color = (c[0], c[1], c[2])
            ld.energy = spec.get("light_energy") or 3.0
            if ld.type == "SUN":
                ld.angle = math.radians(2)
            obj = bpy.data.objects.new(spec["name"], ld)
            coll.objects.link(obj)
        else:
            log("unknown object kind", kind)
            continue
        obj.location = spec.get("location", (0, 0, 0))
        obj.rotation_euler = spec.get("rotation", (0, 0, 0))
        obj.scale = spec.get("scale", (1, 1, 1))
        apply_props(obj, spec.get("props"))
        if spec.get("hidden"):
            obj.hide_set(True)
            obj.hide_render = True
        objs[spec["name"]] = obj
        if spec.get("parent"):
            pending_parent.append((obj, spec["parent"]))
        if spec.get("armature_object"):
            pending_parent.append((obj, None))
        if kind == "armature" and spec.get("actions"):
            actions_by_obj[obj] = spec["actions"]

    for spec in man.get("objects", []):
        if spec["kind"] == "mesh" and spec.get("armature_object"):
            obj = objs[spec["name"]]
            arm = objs.get(spec["armature_object"])
            if arm:
                mod = obj.modifiers.new("Armature", "ARMATURE")
                mod.object = arm
    for obj, parent in pending_parent:
        if parent and parent in objs:
            obj.parent = objs[parent]
            obj.matrix_parent_inverse.identity()
            if obj.type == "MESH" and objs[parent].type == "ARMATURE":
                obj.location = (0, 0, 0)

    active_name = man["settings"].get("active_action") or ""
    for obj, acts in actions_by_obj.items():
        made = build_actions(obj, acts, blob, fps)
        chosen = None
        for a in made:
            if a.name.endswith(active_name) or a.name.split(".")[0].endswith(active_name):
                chosen = a
        if chosen is None and made:
            chosen = made[0]
        obj.animation_data.action = chosen
    return objs


def build_instances(spec, blob, colls, coll):
    """Many collection instances at once (map features)."""
    data = blob.get(spec["instances"]).reshape(-1, 5)
    src = colls.get(spec["instance"])
    parent = bpy.data.objects.new(spec["name"], None)
    coll.objects.link(parent)
    parent.empty_display_size = 0.01
    for i, (x, y, z, rz, s) in enumerate(data):
        o = bpy.data.objects.new("%s.%04d" % (spec["instance"], i), None)
        o.instance_type = "COLLECTION"
        o.instance_collection = src
        o.location = (float(x), float(y), float(z))
        o.rotation_euler = (0.0, 0.0, float(rz))
        o.scale = (float(s), float(s), float(s))
        o.empty_display_size = 0.01
        o.parent = parent
        coll.objects.link(o)


# ------------------------------------------------------------------ scene setup

def setup_scene(man, objs):
    st = man["settings"]
    sc = bpy.context.scene
    sc.render.fps = st.get("fps", 30)
    sc.frame_start = 1
    sc.frame_end = max(st.get("frame_end", 120), 2)
    eng = st.get("engine", "EEVEE")
    sc.render.engine = "CYCLES" if eng == "CYCLES" else eevee_engine_name()
    if sc.render.engine == "CYCLES":
        sc.cycles.samples = 128
        try:
            sc.cycles.use_denoising = True
        except Exception:
            pass
    sc.unit_settings.system = "METRIC"
    if not st.get("setup_scene"):
        return
    world = bpy.data.worlds.new("BAR World") if not sc.world else sc.world
    sc.world = world
    world.use_nodes = True
    bg = world.node_tree.nodes.get("Background")
    wc = st.get("world_color") or (0.42, 0.48, 0.56)
    if bg:
        bg.inputs[0].default_value = (wc[0], wc[1], wc[2], 1.0)
        bg.inputs[1].default_value = st.get("world_strength") or 0.6
        wt = st.get("world_texture")
        if wt and os.path.exists(wt):
            env = world.node_tree.nodes.new("ShaderNodeTexEnvironment")
            env.location = (-300, 300)
            env.image = bpy.data.images.load(wt, check_existing=True)
            if st.get("pack_textures"):
                env.image.pack()
            else:
                try:
                    env.image.filepath = bpy.path.relpath(wt, start=os.path.dirname(os.path.abspath(man["output"])))
                except ValueError:
                    pass
            world.node_tree.links.new(env.outputs["Color"], bg.inputs[0])
            bg.inputs[1].default_value = 1.0
    target = st.get("camera_target", [0, 0, 0])
    r = max(st.get("camera_radius", 5.0), 0.1)
    if not any(o.type == "LIGHT" for o in objs.values()):
        sun_d = bpy.data.lights.new("Sun", "SUN")
        sun_d.energy = 3.5
        sun_d.angle = math.radians(3)
        sun = bpy.data.objects.new("Sun", sun_d)
        sun.rotation_euler = (math.radians(50), 0, math.radians(30))
        sc.collection.objects.link(sun)
    cam_d = bpy.data.cameras.new("Camera")
    cam_d.lens = 50
    cam_d.clip_start = r * 0.01
    cam_d.clip_end = max(r * 100, st.get("clip_end") or 0)
    cam = bpy.data.objects.new("Camera", cam_d)
    sc.collection.objects.link(cam)
    # three-quarter front view (units face -Y)
    d = r * 5.5
    cam.location = (target[0] + d * 0.62, target[1] - d * 0.72, target[2] + d * 0.42)
    look_at(cam, target)
    sc.camera = cam


def look_at(obj, target):
    from mathutils import Vector
    direction = Vector(target) - obj.location
    obj.rotation_euler = direction.to_track_quat("-Z", "Y").to_euler()


# ------------------------------------------------------------------ main

def build(manifest_path):
    t0 = time.time()
    with open(manifest_path) as f:
        man = json.load(f)
    out = man["output"]
    out_dir = os.path.dirname(os.path.abspath(out))
    os.makedirs(out_dir, exist_ok=True)
    clear_scene()
    blob = Blob(man["blob"])
    colls = {}
    for c in man.get("collections", []):
        col = bpy.data.collections.new(c["name"])
        colls[c["name"]] = col
        if hasattr(col, "instance_offset"):
            col.instance_offset = c.get("offset", (0, 0, 0))
    for c in man.get("collections", []):
        parent = colls.get(c.get("parent")) if c.get("parent") else bpy.context.scene.collection
        parent.children.link(colls[c["name"]])
    for c in man.get("collections", []):
        if c.get("hidden"):
            for lc in bpy.context.view_layer.layer_collection.children:
                if lc.name == c["name"]:
                    lc.exclude = True
    imgs = load_images(man, out_dir)
    mats = make_materials(man, imgs)
    objs = build_objects(man, blob, mats, colls)
    setup_scene(man, objs)
    try:
        bpy.context.preferences.filepaths.save_version = 0
    except Exception:
        pass
    bpy.ops.wm.save_as_mainfile(filepath=out, compress=True, relative_remap=True)
    log("wrote", out, "in %.1fs" % (time.time() - t0))


def main():
    argv = sys.argv
    args = argv[argv.index("--") + 1:] if "--" in argv else argv[1:]
    for m in args:
        build(m)


if __name__ == "__main__":
    main()
