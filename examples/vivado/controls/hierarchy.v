// Intentionally pin-shaped instance names. Keep separate from ordinary designs.
module capture(input wire clk, input wire d, output reg q);
  reg sample;
  always @(posedge clk) begin
    sample <= d;
    q <= sample;
  end
endmodule

module named_children(input wire clk, input wire [5:0] d, output wire [5:0] q);
  capture CE       (.clk(clk), .d(d[0]), .q(q[0]));
  capture R        (.clk(clk), .d(d[1]), .q(q[1]));
  capture ENARDEN  (.clk(clk), .d(d[2]), .q(q[2]));
  capture REGCEB   (.clk(clk), .d(d[3]), .q(q[3]));
  capture WADR0    (.clk(clk), .d(d[4]), .q(q[4]));
  capture payload  (.clk(clk), .d(d[5]), .q(q[5]));
endmodule

module hierarchy(input wire clk, input wire [11:0] d, output wire [11:0] q);
  named_children DP   (.clk(clk), .d(d[5:0]),  .q(q[5:0]));
  named_children RAMA (.clk(clk), .d(d[11:6]), .q(q[11:6]));
endmodule
