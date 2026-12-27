# Run in an open Vivado design. Use Vivado's object types and reference
# properties, never the spelling of the last name component, as the labels.
proc sbgraph_export_objects {filename} {
    set cells [get_cells -quiet -hierarchical -include_replicated_objects]
    if {![llength $cells]} { error "no cells in the open design" }
    set out [open $filename {WRONLY CREAT EXCL}]
    try {
        puts $out "kind\tname\tcell\tref_name\tprimitive\tref_pin_name\tdirection"
        foreach cell $cells {
            set name [get_property NAME $cell]
            set ref [get_property REF_NAME $cell]
            set primitive [get_property IS_PRIMITIVE $cell]
            puts $out [join [list cell $name $name $ref $primitive {} {}] "\t"]
            set pins [get_pins -quiet -of_objects $cell]
            if {![llength $pins]} { continue }
            foreach path [get_property NAME $pins] pin [get_property REF_PIN_NAME $pins] \
                    direction [get_property DIRECTION $pins] {
                puts $out [join [list pin $path $name $ref $primitive $pin $direction] "\t"]
            }
        }
    } finally {
        close $out
    }
}
